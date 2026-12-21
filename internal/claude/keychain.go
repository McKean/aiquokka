package claude

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const claudeCredentialsService = "Claude Code-credentials"

// keychainService is the Keychain service Claude Code keeps the login under.
// With $CLAUDE_CONFIG_DIR set, Claude Code keeps one login per config dir, in
// a service named after the dir: the plain name, a dash, and the first 8 hex
// digits of the SHA-256 of the dir as set. Without it, the plain name.
func keychainService() string {
	return keychainServiceFor(os.Getenv("CLAUDE_CONFIG_DIR"))
}

func keychainServiceFor(configDir string) string {
	if configDir == "" {
		return claudeCredentialsService
	}
	sum := sha256.Sum256([]byte(configDir))
	return claudeCredentialsService + "-" + hex.EncodeToString(sum[:])[:8]
}

// errKeychainTimeout is returned when /usr/bin/security blocks, almost always
// on a Keychain permission dialog that SSH cannot show or confirm.
var errKeychainTimeout = errors.New("timed out reading Claude Code credentials from Keychain")

const keychainPromptHint = "a permission dialog may be waiting on the Mac desktop (SSH cannot confirm it). If you already ran `security unlock-keychain`, authorize /usr/bin/security in Keychain Access or copy the OAuth JSON into ~/.claude/.credentials.json"

func classifySecurityError(err error, stderr string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, errKeychainTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %s", errKeychainTimeout, keychainPromptHint)
	}
	msg := strings.TrimSpace(stderr)
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 44 {
		return errKeychainCredentialsNotFound
	}
	if strings.Contains(msg, "could not be found") {
		return errKeychainCredentialsNotFound
	}
	if isKeychainInteractionError(msg) {
		return fmt.Errorf("Keychain is locked or a permission dialog cannot be shown. Run `security unlock-keychain` in this terminal, then retry. If it still fails: %s", keychainPromptHint)
	}
	if msg == "" {
		return fmt.Errorf("reading Claude Code credentials from Keychain: %w", err)
	}
	return fmt.Errorf("reading Claude Code credentials from Keychain: %s", msg)
}

func isKeychainInteractionError(msg string) bool {
	return strings.Contains(msg, "User interaction is not allowed") ||
		strings.Contains(msg, "could not be found in this keychain, because it is locked") ||
		strings.Contains(msg, "Unable to display a dialogue")
}
