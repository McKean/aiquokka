// Package credfile provides locked, atomic 0600 JSON credential persistence and
// safe macOS Keychain stdin command construction.
package credfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const maxCredFileBytes = 1 << 20 // 1 MiB

var pathLocks sync.Map // map[string]*sync.Mutex

func mutexFor(path string) *sync.Mutex {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	v, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// UpdateJSONLocked acquires an in-process mutex and a cross-process advisory
// flock on a sibling lockfile, reads the existing regular JSON object at path,
// invokes mutate on the decoded map, and atomically replaces path with mode
// 0600 (temp file + fsync + rename + directory fsync). It refuses symlinks,
// non-regular files, and non-object JSON (including null), with no truncation
// fallback.
func UpdateJSONLocked(path string, mutate func(raw map[string]json.RawMessage) error) error {
	if mutate == nil {
		return errors.New("credfile: nil mutate callback")
	}
	clean := filepath.Clean(path)
	lockPath := filepath.Join(filepath.Dir(clean), "."+filepath.Base(clean)+".lock")

	mu := mutexFor(lockPath)
	mu.Lock()
	defer mu.Unlock()

	unlock, err := lockFile(lockPath)
	if err != nil {
		return fmt.Errorf("locking %s: %w", clean, err)
	}
	defer unlock()

	if err := checkRegularTarget(clean, true); err != nil {
		return err
	}

	data, err := readBounded(clean, maxCredFileBytes)
	if err != nil {
		return err
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("parsing %s: %w", clean, err)
	}
	if raw == nil {
		return fmt.Errorf("parsing %s: expected JSON object", clean)
	}

	if err := mutate(raw); err != nil {
		return err
	}

	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')

	return writeAtomic0600Unlocked(clean, out, true)
}

// WriteAtomic0600 atomically writes data to path with mode 0600 using a
// sibling temp file, fsync, rename, and directory fsync. It refuses to
// overwrite an existing symlink or non-regular file and never falls back to
// in-place truncation.
func WriteAtomic0600(path string, data []byte) error {
	clean := filepath.Clean(path)
	return writeAtomic0600Unlocked(clean, data, false)
}

func writeAtomic0600Unlocked(path string, data []byte, mustExist bool) error {
	if err := checkRegularTarget(path, mustExist); err != nil {
		return err
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	syncDir(dir)
	return nil
}

func checkRegularTarget(path string, mustExist bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) && !mustExist {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write through symlink %s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to write non-regular file %s", path)
	}
	return nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, nil
}

// SetJSON marshals val and stores it under key in m.
func SetJSON(m map[string]json.RawMessage, key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	m[key] = b
	return nil
}
