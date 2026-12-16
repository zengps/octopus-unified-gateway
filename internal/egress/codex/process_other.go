//go:build !windows

package codex

import (
	"errors"
	"os/exec"
)

// decodeDiagnostic is bytes.decode("utf-8", "backslashreplace").
func decodeDiagnostic(data []byte) string { return backslashReplace(data) }

func helperPlatformError() error {
	return errors.New("codex: SChannel helper transport requires Windows")
}

func configureHelper(_ *exec.Cmd) error { return helperPlatformError() }
