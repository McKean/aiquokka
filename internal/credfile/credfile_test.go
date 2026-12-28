package credfile

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestUpdateJSONLockedTightensModeAndPreservesUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte(`{"keep":"yes","token":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	err := UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
		return SetJSON(raw, "token", "new")
	})
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("mode = %04o, want 0600", got)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["keep"] != "yes" || got["token"] != "new" {
		t.Fatalf("got = %+v, want keep=yes token=new", got)
	}
}

func TestUpdateJSONLockedRejectsNullSymlinkAndDirectory(t *testing.T) {
	t.Run("null json", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "auth.json")
		if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
			return SetJSON(raw, "token", "new")
		})
		if err == nil {
			t.Fatal("UpdateJSONLocked succeeded on JSON null, want error")
		}
	})

	t.Run("target symlink", func(t *testing.T) {
		dir := t.TempDir()
		realPath := filepath.Join(dir, "real.json")
		linkPath := filepath.Join(dir, "link.json")
		if err := os.WriteFile(realPath, []byte(`{"token":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		err := UpdateJSONLocked(linkPath, func(raw map[string]json.RawMessage) error {
			return SetJSON(raw, "token", "new")
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("err = %v, want symlink refusal", err)
		}
		after, _ := os.ReadFile(realPath)
		if string(after) != `{"token":"old"}` {
			t.Fatalf("symlink target was modified: %s", after)
		}
	})

	t.Run("lockfile symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix O_NOFOLLOW test")
		}
		dir := t.TempDir()
		target := filepath.Join(dir, "auth.json")
		victim := filepath.Join(dir, "victim.txt")
		lock := filepath.Join(dir, ".auth.json.lock")
		if err := os.WriteFile(target, []byte(`{"token":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, lock); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		err := UpdateJSONLocked(target, func(raw map[string]json.RawMessage) error {
			return SetJSON(raw, "token", "new")
		})
		if err == nil {
			t.Fatal("UpdateJSONLocked succeeded with symlink lockfile, want error")
		}
	})

	t.Run("directory target", func(t *testing.T) {
		dir := t.TempDir()
		sub := filepath.Join(dir, "auth.json")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		err := UpdateJSONLocked(sub, func(raw map[string]json.RawMessage) error {
			return nil
		})
		if err == nil {
			t.Fatal("UpdateJSONLocked succeeded on directory, want error")
		}
	})
}

func TestUpdateJSONLockedNoTruncationFallbackOnTempFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires non-root Unix permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	lockPath := filepath.Join(dir, ".auth.json.lock")
	orig := `{"token":"must-survive"}`
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-create lockfile so locking succeeds, then make dir read-only so CreateTemp fails.
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
		return SetJSON(raw, "token", "new")
	})
	if err == nil {
		t.Fatal("UpdateJSONLocked succeeded in read-only directory, want error")
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != orig {
		t.Fatalf("file was modified/truncated on failure: got %q, want %q", after, orig)
	}
}

func TestUpdateJSONLockedConcurrentGoroutines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte(`{"count":0}`), 0o644); err != nil {
		t.Fatal(err)
	}

	const workers = 12
	const iters = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				err := UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
					var count int
					if err := json.Unmarshal(raw["count"], &count); err != nil {
						return err
					}
					if err := SetJSON(raw, "count", count+1); err != nil {
						return err
					}
					return SetJSON(raw, fmt.Sprintf("w%d", id), i)
				})
				if err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent update failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("corrupt JSON after concurrent writes: %v\n%s", err, data)
	}
	if got["count"] != workers*iters {
		t.Fatalf("count = %d, want %d (lost updates)", got["count"], workers*iters)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestUpdateJSONLockedCrossProcessFlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix flock test")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte(`{"count":0}`), 0o644); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	const procs = 4
	const iters = 15
	cmds := make([]*exec.Cmd, procs)
	for i := 0; i < procs; i++ {
		cmd := exec.Command(exe, "-test.run=^TestCredfileSubprocessWorker$")
		cmd.Env = append(os.Environ(),
			"CREDFILE_TEST_PATH="+path,
			"CREDFILE_TEST_ITERS="+strconv.Itoa(iters),
			"CREDFILE_TEST_ID="+strconv.Itoa(i),
		)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds[i] = cmd
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("corrupt JSON after cross-process writes: %v\n%s", err, data)
	}
	if got["count"] != procs*iters {
		t.Fatalf("count = %d, want %d (cross-process lost update)", got["count"], procs*iters)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %04o, want 0600", info.Mode().Perm())
	}
}

// TestCredfileSubprocessWorker is invoked by TestUpdateJSONLockedCrossProcessFlock.
func TestCredfileSubprocessWorker(t *testing.T) {
	path := os.Getenv("CREDFILE_TEST_PATH")
	if path == "" {
		return
	}
	iters, err := strconv.Atoi(os.Getenv("CREDFILE_TEST_ITERS"))
	if err != nil {
		t.Fatal(err)
	}
	id := os.Getenv("CREDFILE_TEST_ID")
	for i := 0; i < iters; i++ {
		err := UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
			var count int
			if err := json.Unmarshal(raw["count"], &count); err != nil {
				return err
			}
			if err := SetJSON(raw, "count", count+1); err != nil {
				return err
			}
			return SetJSON(raw, "proc_"+id, i)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuildSecurityAddStdin(t *testing.T) {
	secret := []byte(`{"claudeAiOauth":{"accessToken":"secret-tok","refreshToken":"ref-tok"}}`)
	got, err := BuildSecurityAddStdin("Claude Code-credentials", `alice"bob\c`, secret)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := `add-generic-password -U -s "Claude Code-credentials" -a "alice\"bob\\c" -X `
	if !strings.HasPrefix(got, wantPrefix) || !strings.HasSuffix(got, "\n") {
		t.Fatalf("got = %q, want prefix %q and trailing newline", got, wantPrefix)
	}
	hexPart := strings.TrimSuffix(strings.TrimPrefix(got, wantPrefix), "\n")
	decoded, err := hex.DecodeString(hexPart)
	if err != nil {
		t.Fatalf("hex decode failed: %v", err)
	}
	if string(decoded) != string(secret) {
		t.Fatalf("decoded secret = %q, want %q", decoded, secret)
	}
	if strings.Contains(got, "secret-tok") {
		t.Fatalf("plaintext secret appeared in command: %q", got)
	}

	// Invalid / injection inputs must fail closed.
	bad := []struct {
		service, account string
		secret           []byte
	}{
		{"", "alice", secret},
		{"svc", "", secret},
		{"svc", "alice", nil},
		{"svc\ndelete-generic-password", "alice", secret},
		{"svc", "alice\rbad", secret},
		{"svc\x00", "alice", secret},
	}
	for _, tc := range bad {
		if _, err := BuildSecurityAddStdin(tc.service, tc.account, tc.secret); err == nil {
			t.Errorf("BuildSecurityAddStdin(%q, %q, len=%d) succeeded, want error", tc.service, tc.account, len(tc.secret))
		}
	}
}

func TestBuildSecurityAddStdinLineLimitBoundary(t *testing.T) {
	// Service "Claude Code-credentials" + account "alice" has a 67-byte prefix
	// plus 1 trailing newline (68 bytes total overhead, even), so a 2013-byte
	// secret produces 4094 bytes (<= 4095) and 2014 bytes produces 4096 (> 4095).
	const claudeSvc = "Claude Code-credentials"
	const acct = "alice"

	fitCmd, err := BuildSecurityAddStdin(claudeSvc, acct, bytes.Repeat([]byte("a"), 2013))
	if err != nil {
		t.Fatalf("2013-byte secret failed unexpectedly: %v", err)
	}
	if len(fitCmd) != SecurityInteractiveMaxLineBytes-1 {
		t.Fatalf("len(fitCmd) = %d, want %d", len(fitCmd), SecurityInteractiveMaxLineBytes-1)
	}
	if _, err := BuildSecurityAddStdin(claudeSvc, acct, bytes.Repeat([]byte("a"), 2014)); !errors.Is(err, ErrSecurityCommandTooLong) {
		t.Fatalf("4096-byte command err = %v, want ErrSecurityCommandTooLong", err)
	}

	// An odd-length overhead ("sv" + "a" -> 42-byte prefix + 1 newline = 43)
	// reaches the exact 4095-byte boundary with a 2026-byte secret.
	exactCmd, err := BuildSecurityAddStdin("sv", "a", bytes.Repeat([]byte("b"), 2026))
	if err != nil {
		t.Fatalf("exact 4095-byte command failed unexpectedly: %v", err)
	}
	if len(exactCmd) != SecurityInteractiveMaxLineBytes {
		t.Fatalf("len(exactCmd) = %d, want %d", len(exactCmd), SecurityInteractiveMaxLineBytes)
	}
	if _, err := BuildSecurityAddStdin("sv", "a", bytes.Repeat([]byte("b"), 2027)); !errors.Is(err, ErrSecurityCommandTooLong) {
		t.Fatalf("4097-byte command err = %v, want ErrSecurityCommandTooLong", err)
	}

	// A 2,221-byte compact Claude item
	// with account "alice" (4,510-byte command) must fail closed without
	// echoing the refresh token.
	const synthRefresh = "rt_synthetic_refresh_token_must_not_leak"
	prefix := `{"claudeAiOauth":{"accessToken":"at","refreshToken":"` + synthRefresh + `"},"extra":"`
	suffix := `"}`
	padLen := 2221 - len(prefix) - len(suffix)
	largeItem := []byte(prefix + strings.Repeat("x", padLen) + suffix)
	if len(largeItem) != 2221 {
		t.Fatalf("test item length = %d, want 2221", len(largeItem))
	}
	_, err = BuildSecurityAddStdin(claudeSvc, acct, largeItem)
	if !errors.Is(err, ErrSecurityCommandTooLong) {
		t.Fatalf("large Claude item err = %v, want ErrSecurityCommandTooLong", err)
	}
	if strings.Contains(err.Error(), synthRefresh) || strings.Contains(err.Error(), hex.EncodeToString([]byte(synthRefresh))) {
		t.Fatalf("error leaked refresh token: %q", err.Error())
	}
}

func TestSecurityInteractiveErr(t *testing.T) {
	if err := SecurityInteractiveErr(nil, nil); err != nil {
		t.Fatalf("got %v, want nil", err)
	}
	sentinel := errors.New("exit status 1")
	if err := SecurityInteractiveErr(sentinel, []byte("something")); !errors.Is(err, sentinel) {
		t.Fatalf("got %v, want sentinel", err)
	}

	// Interaction stderr classifies without echoing raw stderr.
	lockStderr := []byte("security: SecKeychainItemCreateFromContent: User interaction is not allowed. secret_hex_deadbeef\n")
	if err := SecurityInteractiveErr(nil, lockStderr); !errors.Is(err, ErrSecurityInteraction) {
		t.Fatalf("got %v, want ErrSecurityInteraction", err)
	} else if strings.Contains(err.Error(), "secret_hex_deadbeef") {
		t.Fatalf("interaction error leaked raw stderr: %q", err.Error())
	}
	if err := SecurityInteractiveErr(sentinel, lockStderr); !errors.Is(err, ErrSecurityInteraction) || !errors.Is(err, sentinel) {
		t.Fatalf("got %v, want ErrSecurityInteraction wrapping sentinel", err)
	} else if strings.Contains(err.Error(), "secret_hex_deadbeef") {
		t.Fatalf("wrapped interaction error leaked raw stderr: %q", err.Error())
	}

	// Simulated Apple security -i unknown command stderr echoing trailing hex
	// must fail without exposing raw stderr or hex token bytes.
	const synthRefresh = "rt_synthetic_refresh_token_must_not_leak"
	echoedHex := hex.EncodeToString([]byte(synthRefresh))
	echoStderr := []byte("security: unknown command: " + echoedHex + "\n")
	err := SecurityInteractiveErr(nil, echoStderr)
	if !errors.Is(err, ErrSecurityWriteFailed) {
		t.Fatalf("got %v, want ErrSecurityWriteFailed", err)
	}
	if strings.Contains(err.Error(), echoedHex) || strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("write error leaked raw stderr: %q", err.Error())
	}
}
