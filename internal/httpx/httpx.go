// Package httpx holds a shared HTTP client and hardened JSON request helpers.
package httpx

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

const (
	// MaxResponseBytes is the maximum 2xx JSON response size accepted by DoJSON.
	MaxResponseBytes = 1 << 20 // 1 MiB

	// maxErrorInspectBytes bounds how much of a non-2xx response is inspected
	// solely to extract a safe structured OAuth error code (never printed raw).
	maxErrorInspectBytes = 64 << 10 // 64 KiB
)

// Client is the shared HTTP client for all providers. Redirects are refused so
// Authorization headers, custom headers, and replayable POST bodies can never
// be forwarded to another host.
var Client = &http.Client{
	Timeout: 15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// StatusError reports a non-2xx HTTP response without leaking raw response
// bodies, untrusted status text, or URL query parameters.
type StatusError struct {
	Method     string
	Endpoint   string
	StatusCode int
	ErrorCode  string
	Redirect   bool
}

func (e *StatusError) Error() string {
	if e.Redirect {
		return fmt.Sprintf("%s %s: HTTP %d (redirect refused)", e.Method, e.Endpoint, e.StatusCode)
	}
	if e.ErrorCode != "" {
		return fmt.Sprintf("%s %s: HTTP %d (%s)", e.Method, e.Endpoint, e.StatusCode, e.ErrorCode)
	}
	return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Endpoint, e.StatusCode)
}

// ValidateEndpoint checks that rawURL is a valid https:// URL (or an http://
// loopback URL on localhost, 127.0.0.1, or ::1 for local tests) and carries no
// embedded userinfo.
func ValidateEndpoint(rawURL string) (*url.URL, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, errors.New("empty endpoint URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("invalid endpoint URL")
	}
	if u.User != nil {
		return nil, errors.New("endpoint URL must not contain userinfo")
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("endpoint URL is missing a host")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u, nil
	case "http":
		if isLoopbackHost(host) {
			return u, nil
		}
		return nil, fmt.Errorf("endpoint %s must use https", sanitizeURL(u))
	default:
		return nil, fmt.Errorf("unsupported endpoint scheme %q (must use https)", u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

// sanitizeURL returns scheme://host/path, stripping userinfo, query, and fragment.
func sanitizeURL(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + u.Host + u.Path
}

// DoJSON executes an HTTP request against a validated endpoint, enforces no
// redirects and bounded response reads (MaxResponseBytes+1), omits raw bodies
// from errors, and JSON-decodes a 2xx response into out when out != nil.
// It returns the HTTP status code (0 if no response was received) and any error.
func DoJSON(ctx context.Context, method, rawURL string, reqBody []byte, out any, mutate func(*http.Request)) (int, error) {
	if method == "" {
		method = http.MethodGet
	}
	u, err := ValidateEndpoint(rawURL)
	if err != nil {
		return 0, err
	}
	safeEndpoint := sanitizeURL(u)

	var bodyReader io.Reader
	if len(reqBody) > 0 {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return 0, fmt.Errorf("building %s %s request: %w", method, safeEndpoint, err)
	}
	if mutate != nil {
		mutate(req)
		if req.URL == nil {
			return 0, errors.New("request URL cleared by mutate hook")
		}
		u2, err := ValidateEndpoint(req.URL.String())
		if err != nil {
			return 0, err
		}
		safeEndpoint = sanitizeURL(u2)
	}

	resp, err := Client.Do(req)
	if err != nil {
		return 0, formatTransportError(method, safeEndpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, &StatusError{
			Method:     method,
			Endpoint:   safeEndpoint,
			StatusCode: resp.StatusCode,
			Redirect:   true,
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorInspectBytes))
		return resp.StatusCode, &StatusError{
			Method:     method,
			Endpoint:   safeEndpoint,
			StatusCode: resp.StatusCode,
			ErrorCode:  extractSafeErrorCode(errBody),
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return resp.StatusCode, &transportError{
			msg:     fmt.Sprintf("reading %s %s: response body read failed", method, safeEndpoint),
			cause:   err,
			timeout: os.IsTimeout(err),
		}
	}
	if int64(len(body)) > MaxResponseBytes {
		return resp.StatusCode, fmt.Errorf("%s %s: response body exceeded %d bytes", method, safeEndpoint, MaxResponseBytes)
	}
	if out == nil {
		return resp.StatusCode, nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, formatDecodeError(method, safeEndpoint, err)
	}
	return resp.StatusCode, nil
}

// GetJSON performs a hardened GET and decodes a JSON body into out.
func GetJSON(ctx context.Context, rawURL string, out any, mutate func(*http.Request)) error {
	_, err := DoJSON(ctx, http.MethodGet, rawURL, nil, out, mutate)
	return err
}

type transportError struct {
	msg     string
	cause   error
	timeout bool
}

func (e *transportError) Error() string   { return e.msg }
func (e *transportError) Unwrap() error   { return e.cause }
func (e *transportError) Timeout() bool   { return e.timeout }
func (e *transportError) Temporary() bool { return e.timeout }

// formatTransportError returns a bounded, secret-free transport diagnostic
// while preserving errors.Is for cancellation, timeouts, and EOF. It never
// echoes raw url.Error strings (such as malformed redirect Location headers).
func formatTransportError(method, safeEndpoint string, err error) error {
	if errors.Is(err, context.Canceled) {
		return &transportError{
			msg:   fmt.Sprintf("%s %s: request canceled", method, safeEndpoint),
			cause: context.Canceled,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &transportError{
			msg:     fmt.Sprintf("%s %s: request timed out", method, safeEndpoint),
			cause:   context.DeadlineExceeded,
			timeout: true,
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &transportError{
			msg:     fmt.Sprintf("%s %s: request timed out", method, safeEndpoint),
			cause:   context.DeadlineExceeded,
			timeout: true,
		}
	}
	if strings.Contains(err.Error(), "Location header") {
		return &transportError{
			msg: fmt.Sprintf("%s %s: redirect refused (malformed Location header)", method, safeEndpoint),
		}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &transportError{
			msg: fmt.Sprintf("%s %s: DNS lookup failed", method, safeEndpoint),
		}
	}
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	var hostErr x509.HostnameError
	var recErr tls.RecordHeaderError
	if errors.As(err, &certErr) || errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr) || errors.As(err, &recErr) {
		return &transportError{
			msg: fmt.Sprintf("%s %s: TLS handshake failed", method, safeEndpoint),
		}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		var errno syscall.Errno
		if errors.As(opErr, &errno) {
			return &transportError{
				msg: fmt.Sprintf("%s %s: network %s failed (%s)", method, safeEndpoint, opErr.Op, errno),
			}
		}
		return &transportError{
			msg: fmt.Sprintf("%s %s: network %s failed", method, safeEndpoint, opErr.Op),
		}
	}
	if errors.Is(err, io.EOF) {
		return &transportError{
			msg:   fmt.Sprintf("%s %s: unexpected EOF", method, safeEndpoint),
			cause: io.EOF,
		}
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return &transportError{
			msg:   fmt.Sprintf("%s %s: unexpected EOF", method, safeEndpoint),
			cause: io.ErrUnexpectedEOF,
		}
	}
	return &transportError{
		msg: fmt.Sprintf("%s %s: request failed", method, safeEndpoint),
	}
}

// formatDecodeError returns a bounded JSON decode diagnostic without untrusted
// response values (including standard UnmarshalTypeError values and arbitrary
// custom UnmarshalJSON error strings).
func formatDecodeError(method, safeEndpoint string, err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Errorf("decoding %s %s: invalid JSON at byte %d", method, safeEndpoint, se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		if te.Type != nil {
			return fmt.Errorf("decoding %s %s: unexpected JSON value for %s at byte %d", method, safeEndpoint, te.Type, te.Offset)
		}
		return fmt.Errorf("decoding %s %s: unexpected JSON value at byte %d", method, safeEndpoint, te.Offset)
	}
	return fmt.Errorf("decoding %s %s: invalid JSON response", method, safeEndpoint)
}

// extractSafeErrorCode reads only the known OAuth error codes required by
// provider refresh flows from a JSON {"error":"..."} body. Any other value
// (including lowercase/hex strings that could echo a credential) is omitted.
func extractSafeErrorCode(body []byte) string {
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	switch payload.Error {
	case "invalid_grant", "invalid_client", "unauthorized_client":
		return payload.Error
	default:
		return ""
	}
}
