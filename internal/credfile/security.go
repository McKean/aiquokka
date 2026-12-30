package credfile

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// SecurityInteractiveMaxLineBytes is the maximum command length (including the
// trailing newline) accepted by macOS `/usr/bin/security -i`'s 4096-byte
// readline buffer (4095 bytes + NUL). Longer commands are split mid-line,
// which can truncate `-X` payloads and echo trailing hex to stderr.
const SecurityInteractiveMaxLineBytes = 4095

var (
	// ErrSecurityCommandTooLong is returned when an interactive `/usr/bin/security -i`
	// command exceeds SecurityInteractiveMaxLineBytes and must not be sent.
	ErrSecurityCommandTooLong = errors.New("keychain command exceeds /usr/bin/security -i line limit")

	// ErrSecurityInteraction indicates macOS Keychain is locked or blocked on a
	// GUI permission prompt.
	ErrSecurityInteraction = errors.New("keychain is locked or user interaction is not allowed")

	// ErrSecurityWriteFailed indicates `/usr/bin/security -i` reported an error
	// on stderr while writing an item; raw stderr is intentionally omitted.
	ErrSecurityWriteFailed = errors.New("/usr/bin/security -i write failed")
)

// BuildSecurityAddStdin formats a single `add-generic-password` command for
// macOS `/usr/bin/security -i` (stdin mode) with the secret hex-encoded via -X.
// Passing the command over stdin keeps secrets out of process argv and avoids
// quoting issues for JSON or multi-line payloads.
func BuildSecurityAddStdin(service, account string, secret []byte) (string, error) {
	if service == "" {
		return "", errors.New("keychain service name is empty")
	}
	if account == "" {
		return "", errors.New("keychain account name is empty")
	}
	if len(secret) == 0 {
		return "", errors.New("keychain secret is empty")
	}
	qService, err := quoteSecurityArg(service)
	if err != nil {
		return "", fmt.Errorf("invalid keychain service: %w", err)
	}
	qAccount, err := quoteSecurityArg(account)
	if err != nil {
		return "", fmt.Errorf("invalid keychain account: %w", err)
	}
	const cmdPrefix = "add-generic-password -U -s "
	const mid = " -a "
	const hexFlag = " -X "
	totalLen := len(cmdPrefix) + len(qService) + len(mid) + len(qAccount) + len(hexFlag) + len(secret)*2 + 1
	if totalLen > SecurityInteractiveMaxLineBytes {
		return "", fmt.Errorf("%w (%d > %d bytes)", ErrSecurityCommandTooLong, totalLen, SecurityInteractiveMaxLineBytes)
	}
	return fmt.Sprintf("%s%s%s%s%s%s\n",
		cmdPrefix, qService, mid, qAccount, hexFlag, hex.EncodeToString(secret)), nil
}

// SecurityInteractiveErr classifies failures from `/usr/bin/security -i`
// without ever copying raw stderr (which may echo command input) into the
// returned error.
func SecurityInteractiveErr(err error, stderr []byte) error {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if isSecurityInteractionStderr(stderr) {
			return fmt.Errorf("%w: %w", ErrSecurityInteraction, err)
		}
		return err
	}
	trimmed := bytes.TrimSpace(stderr)
	if len(trimmed) == 0 {
		return nil
	}
	if isSecurityInteractionStderr(trimmed) {
		return ErrSecurityInteraction
	}
	if bytes.Contains(trimmed, []byte("security:")) || bytes.Contains(trimmed, []byte("unknown command")) {
		return ErrSecurityWriteFailed
	}
	return nil
}

func isSecurityInteractionStderr(stderr []byte) bool {
	return bytes.Contains(stderr, []byte("User interaction is not allowed")) ||
		bytes.Contains(stderr, []byte("because it is locked")) ||
		bytes.Contains(stderr, []byte("Unable to display a dialogue"))
}

func quoteSecurityArg(s string) (string, error) {
	if strings.ContainsAny(s, "\r\n\x00") {
		return "", errors.New("contains control character")
	}
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c == '"' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String(), nil
}
