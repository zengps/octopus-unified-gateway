package profiles

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	FamilyClaudeCode = "claude-code"
	FamilyCodexCLI   = "codex-cli"
)

type Entry struct {
	ID             string          `json:"id"`
	Family         string          `json:"family"`
	Source         string          `json:"source"`
	Capture        string          `json:"capture"`
	ClientHelloHex string          `json:"client_hello_hex,omitempty"`
	ALPN           []string        `json:"alpn,omitempty"`
	JA3            string          `json:"ja3,omitempty"`
	Overrides      json.RawMessage `json:"overrides,omitempty"`
	Default        bool            `json:"default,omitempty"`
}

type fileEntry struct {
	Family         string          `json:"family"`
	Source         string          `json:"source"`
	Capture        string          `json:"capture"`
	ClientHelloHex string          `json:"client_hello_hex,omitempty"`
	ALPN           []string        `json:"alpn,omitempty"`
	JA3            string          `json:"ja3,omitempty"`
	Overrides      json.RawMessage `json:"overrides,omitempty"`
}

type fileFormat struct {
	Default  map[string]string    `json:"default"`
	Profiles map[string]fileEntry `json:"profiles"`
}

type Catalog struct {
	entries  map[string]Entry
	defaults map[string]string
}

func Load(stateDir string) (*Catalog, error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return nil, fmt.Errorf("profile state directory is empty")
	}

	catalog := &Catalog{
		entries:  make(map[string]Entry),
		defaults: make(map[string]string),
	}

	data, err := os.ReadFile(filepath.Join(stateDir, "profiles.json"))
	if os.IsNotExist(err) {
		return catalog, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read profiles.json: %w", err)
	}

	var raw fileFormat
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode profiles.json: %w", err)
	}

	stateRoot, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve profile state directory: %w", err)
	}

	for id, item := range raw.Profiles {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("profile id must not be empty")
		}
		if item.Family != FamilyClaudeCode && item.Family != FamilyCodexCLI {
			return nil, fmt.Errorf("profile %q has invalid family %q", id, item.Family)
		}
		if strings.TrimSpace(item.Capture) == "" {
			return nil, fmt.Errorf("profile %q capture is required", id)
		}

		relative := filepath.Clean(filepath.FromSlash(item.Capture))
		if filepath.IsAbs(relative) ||
			relative == ".." ||
			strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("profile %q capture escapes state directory", id)
		}

		capture := filepath.Join(stateRoot, relative)
		info, err := os.Stat(capture)
		if err != nil {
			return nil, fmt.Errorf("profile %q capture %q: %w", id, item.Capture, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("profile %q capture %q is a directory", id, item.Capture)
		}

		if item.Family == FamilyClaudeCode {
			hello := strings.TrimSpace(item.ClientHelloHex)
			if hello == "" {
				return nil, fmt.Errorf("profile %q client_hello_hex is required", id)
			}
			if _, err := hex.DecodeString(hello); err != nil {
				return nil, fmt.Errorf("profile %q client_hello_hex is invalid: %w", id, err)
			}
		}

		catalog.entries[id] = Entry{
			ID:             id,
			Family:         item.Family,
			Source:         item.Source,
			Capture:        capture,
			ClientHelloHex: item.ClientHelloHex,
			ALPN:           append([]string(nil), item.ALPN...),
			JA3:            item.JA3,
			Overrides:      append(json.RawMessage(nil), item.Overrides...),
		}
	}

	for family, id := range raw.Default {
		if family != FamilyClaudeCode && family != FamilyCodexCLI {
			return nil, fmt.Errorf("default profile family %q is invalid", family)
		}
		entry, ok := catalog.entries[id]
		if !ok {
			return nil, fmt.Errorf("default profile %q for %s does not exist", id, family)
		}
		if entry.Family != family {
			return nil, fmt.Errorf(
				"default profile %q belongs to %q, not %q",
				id, entry.Family, family,
			)
		}
		catalog.defaults[family] = id
		entry.Default = true
		catalog.entries[id] = entry
	}

	return catalog, nil
}

func cloneEntry(entry Entry) Entry {
	entry.ALPN = append([]string(nil), entry.ALPN...)
	entry.Overrides = append(json.RawMessage(nil), entry.Overrides...)
	return entry
}

func (c *Catalog) Get(id string) (Entry, bool) {
	if c == nil {
		return Entry{}, false
	}
	entry, ok := c.entries[id]
	if !ok {
		return Entry{}, false
	}
	return cloneEntry(entry), true
}

func (c *Catalog) Default(family string) (Entry, bool) {
	if c == nil {
		return Entry{}, false
	}
	id, ok := c.defaults[family]
	if !ok {
		return Entry{}, false
	}
	return c.Get(id)
}

func (c *Catalog) List() []Entry {
	if c == nil {
		return []Entry{}
	}
	result := make([]Entry, 0, len(c.entries))
	for _, entry := range c.entries {
		result = append(result, cloneEntry(entry))
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ID < result[j].ID
	})
	return result
}

var currentState struct {
	sync.RWMutex
	catalog *Catalog
}

func SetCurrent(c *Catalog) {
	currentState.Lock()
	currentState.catalog = c
	currentState.Unlock()
}

func Current() *Catalog {
	currentState.RLock()
	defer currentState.RUnlock()
	return currentState.catalog
}
