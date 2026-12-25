//go:build unix

package muse

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// maxStderrBytes caps how much stderr output from `muse serve` is retained in
// memory, keeping the most recent tail so timeout diagnostics still report the
// final line without risking unbounded memory growth.
const maxStderrBytes = 64 << 10

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n >= b.max {
		b.buf = append(b.buf[:0], p[n-b.max:]...)
		return n, nil
	}
	if over := len(b.buf) + n - b.max; over > 0 {
		copy(b.buf, b.buf[over:])
		b.buf = b.buf[:len(b.buf)-over]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// startMuseServe starts `muse serve --no-session-log` in its own process
// group, so stop ends the launcher script's children with it.
func startMuseServe(ctx context.Context) (*serveConn, error) {
	path, err := exec.LookPath("muse")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, "serve", "--no-session-log")
	// The launcher checks for an update in the background now and then. It
	// would do so in this process group and be killed mid-download a moment
	// later, so the check is left to the user's own runs of the CLI.
	cmd.Env = append(os.Environ(), "MUSE_NO_AUTO_UPDATE=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Anything still holding the pipes after the kill must not hold up Wait.
	cmd.WaitDelay = time.Second
	stderr := &tailBuffer{max: maxStderrBytes}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = stdin.Close()
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		})
	}
	// stderr is read only after Wait: the copy into it has finished then, so
	// a host that ended on its own has its tail preserved up to maxStderrBytes.
	diagnostics := func() string {
		stop()
		return stderr.String()
	}
	return &serveConn{in: stdin, out: stdout, stop: stop, diagnostics: diagnostics}, nil
}
