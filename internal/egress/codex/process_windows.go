//go:build windows

package codex

import (
	"os/exec"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var multiByteToWideChar = syscall.NewLazyDLL("kernel32.dll").NewProc("MultiByteToWideChar")

// decodeDiagnostic follows the bridge's bytes.decode("mbcs", "backslashreplace"):
// redirected .NET Console.Error writes the ANSI code page. Bytes that are not
// valid in that code page fall back to \xNN escapes of non-UTF-8 bytes.
func decodeDiagnostic(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	const cpACP, mbErrInvalidChars = 0, 8
	source, size := uintptr(unsafe.Pointer(&data[0])), uintptr(len(data))
	n, _, _ := multiByteToWideChar.Call(cpACP, mbErrInvalidChars, source, size, 0, 0)
	if n == 0 {
		return backslashReplace(data)
	}
	wide := make([]uint16, n)
	written, _, _ := multiByteToWideChar.Call(cpACP, mbErrInvalidChars, source, size, uintptr(unsafe.Pointer(&wide[0])), n)
	if written == 0 {
		return backslashReplace(data)
	}
	return string(utf16.Decode(wide[:written]))
}

func helperPlatformError() error { return nil }

func configureHelper(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	return nil
}
