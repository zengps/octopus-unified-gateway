package claude

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bestruirui/octopus/internal/egress"
)

// Profile contains the ordered request shape captured from Claude Code.
// HeaderOrder preserves the capture's names, values, casing, and duplicates.
// BodyOrder contains the capture request body's top-level JSON keys.
type Profile struct {
	HeaderOrder []egress.Header
	BodyOrder   []string
	CapturePath string
}

// LoadProfile loads the first captured request, blanking slots owned by this
// transport while retaining their order.
func LoadProfile(capturePath string) (*Profile, error) {
	data, err := os.ReadFile(capturePath)
	if err != nil {
		return nil, fmt.Errorf("claude: read profile capture: %w", err)
	}

	var capture struct {
		Requests []struct {
			Headers  json.RawMessage `json:"headers"`
			BodyText string          `json:"body_text"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(data, &capture); err != nil {
		return nil, fmt.Errorf("claude: decode profile capture: %w", err)
	}
	if len(capture.Requests) == 0 {
		return nil, fmt.Errorf("claude: profile capture %q has no requests", capturePath)
	}

	rawHeaders := bytesTrimSpace(capture.Requests[0].Headers)
	if len(rawHeaders) == 0 || string(rawHeaders) == "null" {
		return nil, fmt.Errorf("claude: profile capture %q has no ordered headers", capturePath)
	}
	if rawHeaders[0] == '{' {
		var wrapper map[string]json.RawMessage
		if err := json.Unmarshal(rawHeaders, &wrapper); err != nil {
			return nil, fmt.Errorf("claude: decode ordered headers: %w", err)
		}
		rawHeaders = bytesTrimSpace(wrapper["headers_ordered"])
	}
	if len(rawHeaders) == 0 || rawHeaders[0] != '[' {
		return nil, fmt.Errorf("claude: profile capture %q has no ordered headers", capturePath)
	}

	var pairs [][]json.RawMessage
	if err := json.Unmarshal(rawHeaders, &pairs); err != nil {
		return nil, fmt.Errorf("claude: decode ordered headers: %w", err)
	}
	if len(pairs) == 0 {
		return nil, fmt.Errorf("claude: profile capture %q has no ordered headers", capturePath)
	}

	profile := &Profile{CapturePath: capturePath}
	for i, pair := range pairs {
		if len(pair) < 2 {
			return nil, fmt.Errorf("claude: capture header %d is not a name/value pair", i)
		}
		var name, value string
		if err := json.Unmarshal(pair[0], &name); err != nil {
			return nil, fmt.Errorf("claude: capture header %d has invalid name: %w", i, err)
		}
		if err := json.Unmarshal(pair[1], &value); err != nil {
			return nil, fmt.Errorf("claude: capture header %d has invalid value: %w", i, err)
		}
		if ownedHeader(name) {
			value = ""
		}
		profile.HeaderOrder = append(profile.HeaderOrder, egress.Header{Name: name, Value: value})
	}

	bodyText := capture.Requests[0].BodyText
	if strings.TrimSpace(bodyText) == "" {
		return nil, fmt.Errorf("claude: profile capture %q has no request body_text", capturePath)
	}
	body, err := decodeOrderedJSON([]byte(bodyText))
	if err != nil {
		return nil, fmt.Errorf("claude: decode captured request body: %w", err)
	}
	root, ok := body.(*orderedObject)
	if !ok {
		return nil, fmt.Errorf("claude: captured request body is not a JSON object")
	}
	profile.BodyOrder = append(profile.BodyOrder, root.keys...)
	return profile, nil
}

func bytesTrimSpace(data []byte) []byte {
	return []byte(strings.TrimSpace(string(data)))
}

func ownedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "x-api-key", "host", "content-length",
		"x-claude-code-session-id", "accept-encoding":
		return true
	default:
		return false
	}
}

// Seed holds the local identity seed. Its bytes are intentionally opaque.
type Seed struct {
	raw []byte
}

// ReadSeed reads an existing seed without creating one. Displaying an
// account's derived device_id must never mint an identity, so a missing seed
// is reported as os.ErrNotExist and the page leaves the prefix empty.
func ReadSeed(path string) (*Seed, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("claude: read identity seed %q: %w", path, err)
	}
	return newSeed(path, raw)
}

// LoadOrCreateSeed reads a seed or creates one as an atomic same-directory
// link to a completely written temporary file.
func LoadOrCreateSeed(path string) (*Seed, error) {
	seed, err := ReadSeed(path)
	if err == nil {
		return seed, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("claude: create seed directory: %w", err)
	}

	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return nil, fmt.Errorf("claude: generate identity seed: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("claude: create temporary seed: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("claude: protect temporary seed: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("claude: write temporary seed: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("claude: sync temporary seed: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("claude: close temporary seed: %w", err)
	}

	// Linking is atomic and does not replace a seed created concurrently by
	// another process. The temporary file is in the same directory/filesystem.
	if err := os.Link(tmpName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			existing, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil, fmt.Errorf("claude: read concurrently created seed: %w", readErr)
			}
			return newSeed(path, existing)
		}
		return nil, fmt.Errorf("claude: atomically install identity seed: %w", err)
	}
	return newSeed(path, raw)
}

func newSeed(path string, raw []byte) (*Seed, error) {
	if len(raw) < 32 {
		return nil, fmt.Errorf("claude: identity seed %q is %d bytes, want at least 32", path, len(raw))
	}
	return &Seed{raw: append([]byte(nil), raw...)}, nil
}

// Digest derives one stable identity value from the seed and the account
// namespace. It is exported so the admin page can show the same device_id the
// transport writes, without running a request.
func (s *Seed) Digest(namespace, purpose, value string) [sha256.Size]byte {
	mac := hmacSHA256(s.raw, []byte(namespace+"\x00"+purpose+"\x00"+value))
	var digest [sha256.Size]byte
	copy(digest[:], mac)
	return digest
}

func hmacSHA256(key, message []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(message)
	return h.Sum(nil)
}

// ProfileDigestHex is Digest in lowercase hex, the form the transport puts in
// metadata.
func ProfileDigestHex(seed *Seed, namespace, purpose, value string) string {
	digest := seed.Digest(namespace, purpose, value)
	return hex.EncodeToString(digest[:])
}
