package claude

import (
	"context"
	"encoding/hex"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/McKean/aiquokka/internal/credfile"
)

func TestClassifySecurityErrorNotFoundExitCode(t *testing.T) {
	err := exec.Command("sh", "-c", "exit 44").Run()
	got := classifySecurityError(err, "")
	if !errors.Is(got, errKeychainCredentialsNotFound) {
		t.Fatalf("got %v, want errKeychainCredentialsNotFound", got)
	}
}

func TestClassifySecurityErrorNotFoundMessage(t *testing.T) {
	err := classifySecurityError(errors.New("exit status 1"), "The specified item could not be found in the keychain.")
	if !errors.Is(err, errKeychainCredentialsNotFound) {
		t.Fatalf("got %v, want errKeychainCredentialsNotFound", err)
	}
}

func TestClassifySecurityErrorOther(t *testing.T) {
	err := classifySecurityError(errors.New("exit status 1"), "User interaction is not allowed.")
	if errors.Is(err, errKeychainCredentialsNotFound) {
		t.Fatal("classified a permission error as not found")
	}
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "security unlock-keychain") {
		t.Fatalf("expected unlock-keychain hint, got %v", err)
	}
}

func TestClassifySecurityErrorCanceled(t *testing.T) {
	err := classifySecurityError(context.Canceled, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestClassifySecurityErrorTimeout(t *testing.T) {
	err := classifySecurityError(errKeychainTimeout, "")
	if !errors.Is(err, errKeychainTimeout) {
		t.Fatalf("got %v, want errKeychainTimeout", err)
	}
	if !strings.Contains(err.Error(), "permission dialog") {
		t.Fatalf("expected permission-dialog hint, got %v", err)
	}
}

func TestClassifySecurityWriteErrorOmitsRawStderr(t *testing.T) {
	echoedHex := hex.EncodeToString([]byte("rt_synthetic_refresh_token_claude"))
	stderr := []byte("security: unknown command: " + echoedHex + "\n")

	err := classifySecurityWriteError(credfile.SecurityInteractiveErr(nil, stderr))
	if err == nil {
		t.Fatal("expected error for security -i stderr diagnostic")
	}
	if strings.Contains(err.Error(), echoedHex) || strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("write error leaked raw stderr: %q", err.Error())
	}

	lockErr := classifySecurityWriteError(credfile.SecurityInteractiveErr(nil, []byte("security: User interaction is not allowed. "+echoedHex)))
	if lockErr == nil || !strings.Contains(lockErr.Error(), "security unlock-keychain") {
		t.Fatalf("got %v, want unlock-keychain hint", lockErr)
	}
	if strings.Contains(lockErr.Error(), echoedHex) {
		t.Fatalf("lock error leaked raw stderr: %q", lockErr.Error())
	}

	if got := classifySecurityWriteError(credfile.SecurityInteractiveErr(errKeychainTimeout, stderr)); !errors.Is(got, errKeychainTimeout) {
		t.Fatalf("got %v, want errKeychainTimeout", got)
	}
	if got := classifySecurityWriteError(credfile.SecurityInteractiveErr(context.Canceled, stderr)); !errors.Is(got, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", got)
	}
}

func TestClassifySecurityErrorRedactsUnknownStderr(t *testing.T) {
	err := classifySecurityError(errors.New("exit status 1"), "private diagnostic")
	if err == nil || strings.Contains(err.Error(), "private diagnostic") || !strings.Contains(err.Error(), "Keychain") {
		t.Fatal("expected a redacted Keychain read failure")
	}
}
