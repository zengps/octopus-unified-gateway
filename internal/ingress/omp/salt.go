package omp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const saltChars = 64

// LoadSalt reads the device salt in the bridges' omp-bridge-device-salt format:
// the stripped text, accepted when it is exactly 64 characters. A missing or
// invalid file is replaced by two uuid4 hex strings, written to a temporary
// file and renamed into place so a crash never leaves a short salt.
func LoadSalt(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if !utf8.Valid(raw) {
			// Python would fail reading it; overwriting could destroy a real salt.
			return nil, fmt.Errorf("device salt %s is not UTF-8 text", path)
		}
		got := strings.TrimFunc(string(raw), isPySpace)
		if utf8.RuneCountInString(got) == saltChars {
			return []byte(got), nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("device salt %s: %w", path, err)
	}
	a, b := uuid4(), uuid4()
	fresh := []byte(hex.EncodeToString(a[:]) + hex.EncodeToString(b[:]))
	if err := writeAtomic(path, fresh); err != nil {
		return nil, fmt.Errorf("device salt %s: %w", path, err)
	}
	return fresh, nil
}

// isPySpace is str.isspace: Unicode White_Space plus the \x1c-\x1f separators.
func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".omp-device-salt-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op once renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

// uuid4 is uuid.uuid4(). crypto/rand.Read never returns an error since Go 1.24.
func uuid4() [16]byte {
	var u [16]byte
	_, _ = rand.Read(u[:])
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return u
}

// newSessionID is str(uuid.uuid4()); a variable so tests can pin it.
var newSessionID = func() string {
	u := uuid4()
	h := hex.EncodeToString(u[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// deviceID is sha256("<salt>|<scope>|<value>") in hex, the bridges' device_id_for.
func deviceID(salt []byte, scope, val string) string {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte("|" + scope + "|" + val))
	return hex.EncodeToString(h.Sum(nil))
}
