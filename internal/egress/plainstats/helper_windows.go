//go:build windows

package plainstats

import (
	"errors"
	"io"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// startHelperProbe starts codex_xport against the loopback listener. The
// helper reads its request from stdin before it connects, so the write and the
// close below are what make it dial; a helper that never connects is killed by
// the caller's deferred stop.
func startHelperProbe(path string, port int, timeout time.Duration) (func(), error) {
	command := exec.Command(path,
		"--target", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--sni", "localhost",
		"--read-timeout-ms", strconv.FormatInt(timeout.Milliseconds(), 10),
	)
	// The same hidden-window flag the transport uses: a probe must not flash a
	// console on the desktop.
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, errors.New("plainstats: helper stdin: " + err.Error())
	}
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		return nil, errors.New("plainstats: start codex helper: " + err.Error())
	}
	_, _ = io.WriteString(stdin, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	_ = stdin.Close()

	stop := func() {
		if command.Process != nil {
			_ = command.Process.Kill()
		}
		_ = command.Wait()
	}
	return stop, nil
}