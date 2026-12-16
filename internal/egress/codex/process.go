package codex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// helperProcess is one codex_xport child. The pipes are created here rather
// than by exec so Cmd.Wait never closes stdout under unread response bytes.
type helperProcess struct {
	cmd        *exec.Cmd
	stdin      *os.File
	stdout     *os.File
	out        *bufio.Reader
	diagnostic diagnosticBuffer
	waitDone   chan struct{} // closed once the child has been collected
	stopDone   chan struct{} // closed by abort
	stopOnce   sync.Once
	aborted    atomic.Bool
}

// diagnosticBuffer keeps the first 4096 stderr bytes, like the bridge's
// bounded stderr read.
type diagnosticBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *diagnosticBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	if room := 4096 - len(b.data); room > 0 {
		b.data = append(b.data, p[:min(room, len(p))]...)
	}
	b.mu.Unlock()
	return len(p), nil
}

func (b *diagnosticBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(bytes.TrimSpace([]byte(decodeDiagnostic(b.data))))
}

// startHelper runs Start in its own goroutine: CreateProcess cannot be
// interrupted, so a cancel returns at once and the late-start reaper kills and
// collects a child that appears afterwards. Once started, a watcher aborts the
// child when ctx ends, which also unblocks any pipe read or write.
func startHelper(ctx context.Context, path string, args []string) (*helperProcess, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	if err := configureHelper(cmd); err != nil {
		return nil, err
	}
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		_ = inRead.Close()
		_ = inWrite.Close()
		return nil, err
	}
	p := &helperProcess{cmd: cmd, stdin: inWrite, stdout: outRead,
		out: bufio.NewReaderSize(outRead, 32<<10), waitDone: make(chan struct{}), stopDone: make(chan struct{})}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inRead, outWrite, &p.diagnostic
	cmd.WaitDelay = 250 * time.Millisecond
	started := make(chan error, 1)
	go func() {
		err := cmd.Start()
		_ = inRead.Close()
		_ = outWrite.Close()
		if err != nil {
			close(p.waitDone)
		} else {
			go func() { _ = cmd.Wait(); close(p.waitDone) }()
		}
		started <- err
	}()
	select {
	case <-ctx.Done():
		go func() { <-started; p.reap() }()
		return nil, ctx.Err()
	case err := <-started:
		if err != nil {
			p.abort()
			return nil, fmt.Errorf("codex: start helper: %w", err)
		}
	}
	go func() {
		select {
		case <-ctx.Done():
			p.abort()
		case <-p.stopDone:
		}
	}()
	return p, nil
}

func (p *helperProcess) stdoutReader() *bufio.Reader { return p.out }

// abort kills first and closes the pipes second: a keepalive helper may still
// be blocked on its socket read, and closing stdout under it would not unblock
// the child, only our reader.
func (p *helperProcess) abort() {
	p.stopOnce.Do(func() {
		p.aborted.Store(true)
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_ = p.stdin.Close()
		_ = p.stdout.Close()
		close(p.stopDone)
	})
}

// reap kills a live helper and collects it exactly once; a helper that exited
// on its own is still collected through waitDone.
func (p *helperProcess) reap() {
	p.abort()
	<-p.waitDone
}

func (p *helperProcess) writeRequest(ctx context.Context, head, body []byte) error {
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(p.stdin, io.MultiReader(bytes.NewReader(head), bytes.NewReader(body)))
		if closeErr := p.stdin.Close(); err == nil {
			err = closeErr
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("codex: write helper request: %w", err)
		}
		return nil
	case <-ctx.Done():
		p.abort()
		<-done
		return ctx.Err()
	}
}

// helperHeadError turns a short stdout into the bridge's diagnostic: the byte
// count, the helper's exit status and its bounded stderr, if it got that far.
func helperHeadError(p *helperProcess, err error) error {
	if timed := abortedCause(p); timed != nil {
		return timed
	}
	select {
	case <-p.waitDone:
	case <-time.After(250 * time.Millisecond):
	}
	received := 0
	if partial, ok := err.(*errIncompleteHead); ok {
		received = partial.received
	}
	code := "None"
	if p.cmd.ProcessState != nil {
		code = fmt.Sprint(p.cmd.ProcessState.ExitCode())
	}
	message := fmt.Sprintf("transport ended before complete HTTP response headers (%d bytes; exit %s)", received, code)
	if text := p.diagnostic.text(); text != "" {
		message += ": " + text
	}
	return errors.New(message)
}

func abortedCause(p *helperProcess) error {
	if p.aborted.Load() {
		return errAborted
	}
	return nil
}

var errAborted = errors.New("codex: exchange aborted")

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
