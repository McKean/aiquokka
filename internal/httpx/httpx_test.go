package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func withTransport(t *testing.T, rt http.RoundTripper) {
	t.Helper()
	orig := Client.Transport
	Client.Transport = rt
	t.Cleanup(func() { Client.Transport = orig })
}

func TestValidateEndpoint(t *testing.T) {
	allowed := []string{
		"https://api.example.com/v1/usage",
		"HTTPS://api.example.com/v1/usage?foo=bar",
		"http://127.0.0.1:8080/test",
		"http://127.0.0.1/test",
		"http://localhost:9000/test",
		"http://LOCALHOST/test",
		"http://[::1]:8080/test",
	}
	for _, raw := range allowed {
		if _, err := ValidateEndpoint(raw); err != nil {
			t.Errorf("ValidateEndpoint(%q) unexpected error: %v", raw, err)
		}
	}

	rejected := []string{
		"",
		"   ",
		"/relative/path",
		"http://api.example.com/v1/usage",
		"http://localhost.evil.com/v1/usage",
		"http://127.0.0.1.evil.com/v1/usage",
		"http://169.254.169.254/latest/meta-data",
		"ftp://api.example.com/v1/usage",
		"file:///etc/passwd",
		"https://user:secret@api.example.com/v1/usage",
		"https:///missing-host",
	}
	for _, raw := range rejected {
		if _, err := ValidateEndpoint(raw); err == nil {
			t.Errorf("ValidateEndpoint(%q) succeeded, want error", raw)
		}
	}
}

func TestDoJSONRefusesRedirectsWithoutSecondHop(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()

	for _, code := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/steal", code)
			}))
			defer redirectSrv.Close()

			var out map[string]any
			status, err := DoJSON(context.Background(), http.MethodPost, redirectSrv.URL+"/token", []byte(`{"refresh_token":"secret"}`), &out, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer super-secret-token")
				r.Header.Set("X-Custom-Secret", "custom-val")
			})
			if err == nil {
				t.Fatalf("DoJSON succeeded on %d redirect, want error", code)
			}
			if status != code {
				t.Fatalf("status = %d, want %d", status, code)
			}
			var se *StatusError
			if !errors.As(err, &se) || !se.Redirect || se.StatusCode != code {
				t.Fatalf("err = %v, want *StatusError{Redirect:true, StatusCode:%d}", err, code)
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target received %d hit(s), want 0", targetHits.Load())
			}
		})
	}
}

func TestDoJSONRejectsNonHTTPSBeforeNetwork(t *testing.T) {
	called := false
	withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("should not be called")
	}))

	status, err := DoJSON(context.Background(), http.MethodGet, "http://insecure.example.com/v1/usage?api_key=leak-me", nil, nil, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer top-secret")
	})
	if err == nil {
		t.Fatal("DoJSON succeeded on non-HTTPS endpoint, want error")
	}
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if called {
		t.Fatal("transport was invoked for non-HTTPS endpoint")
	}
	if strings.Contains(err.Error(), "leak-me") {
		t.Fatalf("error leaked query parameter: %q", err.Error())
	}
}

func TestDoJSONOmitsRawErrorBodyAndPreservesSafeOAuthCode(t *testing.T) {
	secrets := []string{
		"Bearer super-secret-bearer",
		"sk-ant-secret-key-12345",
		"GOCSPX-secretclientvalue12345678",
		"eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"victim@example.com",
		"raw-untrusted-status-text",
		"query_secret_value",
	}

	t.Run("raw secrets omitted", func(t *testing.T) {
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"error":"Bearer super-secret-bearer","error_description":"sk-ant-secret-key-12345 GOCSPX-secretclientvalue12345678 eyJhbGciOiJIUzI1NiJ9.payload.sig victim@example.com"}`
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Status:     "401 raw-untrusted-status-text",
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}))

		status, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/usage?token=query_secret_value", nil, nil, nil)
		if status != http.StatusUnauthorized || err == nil {
			t.Fatalf("got status=%d err=%v, want 401 error", status, err)
		}
		var se *StatusError
		if !errors.As(err, &se) {
			t.Fatalf("err = %T, want *StatusError", err)
		}
		if se.ErrorCode != "" {
			t.Fatalf("ErrorCode = %q, want empty for unsafe error string", se.ErrorCode)
		}
		msg := err.Error()
		for _, s := range secrets {
			if strings.Contains(msg, s) {
				t.Errorf("error message leaked %q: %s", s, msg)
			}
		}
		if !strings.Contains(msg, "HTTP 401") {
			t.Errorf("error message = %q, want HTTP 401", msg)
		}
	})

	t.Run("safe OAuth error code extracted", func(t *testing.T) {
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"error":"invalid_client","error_description":"client secret GOCSPX-leak123 rejected"}`
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Status:     "401 Unauthorized",
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}))

		status, err := DoJSON(context.Background(), http.MethodPost, "https://oauth2.googleapis.com/token", []byte("grant_type=refresh_token"), nil, nil)
		if status != http.StatusUnauthorized || err == nil {
			t.Fatalf("got status=%d err=%v, want 401 error", status, err)
		}
		var se *StatusError
		if !errors.As(err, &se) {
			t.Fatalf("err = %T, want *StatusError", err)
		}
		if se.ErrorCode != "invalid_client" {
			t.Fatalf("ErrorCode = %q, want invalid_client", se.ErrorCode)
		}
		if strings.Contains(err.Error(), "GOCSPX") {
			t.Fatalf("error leaked description: %q", err.Error())
		}
	})
}

type failingReader struct {
	prefix []byte
	err    error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.prefix) > 0 {
		n := copy(p, f.prefix)
		f.prefix = f.prefix[n:]
		return n, nil
	}
	return 0, f.err
}

func (f *failingReader) Close() error { return nil }

func TestDoJSONChecksBodyReadErrors(t *testing.T) {
	readBoom := errors.New("private trailer value")
	withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Body:       &failingReader{prefix: []byte(`{"ok":true}`), err: readBoom},
			Request:    r,
		}, nil
	}))

	var out map[string]any
	status, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/usage", nil, &out, nil)
	if !errors.Is(err, readBoom) || strings.Contains(err.Error(), readBoom.Error()) {
		t.Fatalf("got status=%d err=%v, want readBoom", status, err)
	}
}

func TestDoJSONBoundsResponseSize(t *testing.T) {
	makeJSON := func(total int) string {
		prefix := `{"v":"`
		suffix := `"}`
		return prefix + strings.Repeat("a", total-len(prefix)-len(suffix)) + suffix
	}

	t.Run("exact limit succeeds", func(t *testing.T) {
		payload := makeJSON(MaxResponseBytes)
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(payload)),
				Request:    r,
			}, nil
		}))

		var out struct {
			V string `json:"v"`
		}
		status, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/usage", nil, &out, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("got status=%d err=%v, want 200 nil", status, err)
		}
	})

	t.Run("limit+1 rejected", func(t *testing.T) {
		payload := makeJSON(MaxResponseBytes + 1)
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(payload)),
				Request:    r,
			}, nil
		}))

		var out map[string]any
		_, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/usage", nil, &out, nil)
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("err = %v, want size-exceeded error", err)
		}
	})
}

func TestDoJSONSanitizesTransportErrorAndPreservesContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := GetJSON(ctx, "https://api.example.com/v1/usage?access_token=supersecret", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "supersecret") {
		t.Fatalf("err leaked query secret: %q", err.Error())
	}

	tctx, tcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer tcancel()
	err = GetJSON(tctx, "https://api.example.com/v1/usage?access_token=timeoutsecret", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if strings.Contains(err.Error(), "timeoutsecret") {
		t.Fatalf("err leaked query secret: %q", err.Error())
	}
}

func TestDoJSONRedactsMalformedRedirectLocation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://evil.example/%zz?access_token=super-secret-redirect-tok")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	_, err := DoJSON(context.Background(), http.MethodGet, srv.URL+"/token", nil, nil, nil)
	if err == nil {
		t.Fatal("DoJSON succeeded on malformed 302 Location, want error")
	}
	msg := err.Error()
	for _, secret := range []string{"super-secret-redirect-tok", "access_token", "evil.example", "%zz"} {
		if strings.Contains(msg, secret) {
			t.Errorf("malformed redirect error leaked %q: %s", secret, msg)
		}
	}
	if !strings.Contains(msg, "redirect refused") {
		t.Errorf("err = %q, want redirect refused diagnostic", msg)
	}
}

func TestDoJSONRejectsReflectedHexTokenInErrorField(t *testing.T) {
	// 32-char lowercase hex starting with [a-f] matches the former identifier
	// grammar ^[a-z][a-z0-9_]{1,47}$ and must never be reflected in errors.
	const hexSecret = "abcdef0123456789abcdef0123456789"
	const underscoreSecret = "sk_live_secret_token_value_12345"

	for _, tok := range []string{hexSecret, underscoreSecret} {
		t.Run(tok, func(t *testing.T) {
			withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{"error":%q}`, tok)
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Status:     "400 Bad Request",
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}))

			status, err := DoJSON(context.Background(), http.MethodPost, "https://oauth.example.com/token", nil, nil, nil)
			if status != http.StatusBadRequest || err == nil {
				t.Fatalf("got status=%d err=%v, want 400 error", status, err)
			}
			var se *StatusError
			if !errors.As(err, &se) {
				t.Fatalf("err = %T, want *StatusError", err)
			}
			if se.ErrorCode != "" {
				t.Fatalf("ErrorCode = %q, want empty for reflected token", se.ErrorCode)
			}
			if strings.Contains(err.Error(), tok) {
				t.Fatalf("error leaked reflected token %q: %s", tok, err.Error())
			}
		})
	}

	// Allowlisted OAuth codes required by provider refresh flows remain extracted.
	for _, code := range []string{"invalid_grant", "invalid_client", "unauthorized_client"} {
		t.Run("allow_"+code, func(t *testing.T) {
			withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{"error":%q}`, code)
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Status:     "400 Bad Request",
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}))
			_, err := DoJSON(context.Background(), http.MethodPost, "https://oauth.example.com/token", nil, nil, nil)
			var se *StatusError
			if !errors.As(err, &se) || se.ErrorCode != code {
				t.Fatalf("err = %v, want ErrorCode %q", err, code)
			}
		})
	}
}

type verboseUnmarshalField struct{}

func (v *verboseUnmarshalField) UnmarshalJSON(b []byte) error {
	return fmt.Errorf("verbose decoder echoed raw value: %s", string(b))
}

func TestDoJSONBoundsAndRedactsDecodeErrors(t *testing.T) {
	t.Run("overflowing 900k-digit number", func(t *testing.T) {
		digits := strings.Repeat("9", 900_000)
		payload := `{"expires_in":` + digits + `}`
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(payload)),
				Request:    r,
			}, nil
		}))

		var out struct {
			ExpiresIn int64 `json:"expires_in"`
		}
		status, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/token", nil, &out, nil)
		if status != http.StatusOK || err == nil {
			t.Fatalf("got status=%d err=%v, want 200 decode error", status, err)
		}
		if len(err.Error()) > 256 {
			t.Fatalf("decode error not bounded: len=%d", len(err.Error()))
		}
		if strings.Contains(err.Error(), "999999") {
			t.Fatalf("decode error echoed overflowing number: %q", err.Error())
		}
	})

	t.Run("custom UnmarshalJSON returning huge response value", func(t *testing.T) {
		marker := "SECRET_RESPONSE_MARKER_900K"
		payload := `{"val":"` + marker + strings.Repeat("z", 900_000) + `"}`
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(payload)),
				Request:    r,
			}, nil
		}))

		var out struct {
			Val verboseUnmarshalField `json:"val"`
		}
		status, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/usage", nil, &out, nil)
		if status != http.StatusOK || err == nil {
			t.Fatalf("got status=%d err=%v, want 200 decode error", status, err)
		}
		if len(err.Error()) > 256 {
			t.Fatalf("decode error not bounded: len=%d", len(err.Error()))
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "zzzzzz") {
			t.Fatalf("decode error leaked custom UnmarshalJSON value: %q", err.Error())
		}
	})

	t.Run("syntax error omits response body", func(t *testing.T) {
		withTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader("sk-secret-token-not-json")),
				Request:    r,
			}, nil
		}))

		var out map[string]any
		_, err := DoJSON(context.Background(), http.MethodGet, "https://api.example.com/v1/usage", nil, &out, nil)
		if err == nil {
			t.Fatal("expected syntax decode error")
		}
		if strings.Contains(err.Error(), "sk-secret") {
			t.Fatalf("syntax error leaked body: %q", err.Error())
		}
	})
}
