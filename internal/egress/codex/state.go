package codex

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
)

type session struct {
	SessionID       string `json:"session_id"`
	ContextWindowID string `json:"context_window_id"`
	CreatedMS       int64  `json:"created_ms"`
}
type stateData struct {
	Installations map[string]string  `json:"installations"`
	Sessions      map[string]session `json:"sessions"`
}
type State struct {
	mu     sync.Mutex
	dir    string
	seed   []byte
	data   stateData
	pruned bool
}

// Identity contains one stable session and one newly-created turn. All three
// installation-id slots must use InstallationID from this same snapshot.
type Identity struct {
	InstallationID      string
	SessionID           string
	ThreadID            string
	WindowID            string
	ContextWindowID     string
	TurnID              string
	RootTurnID          string
	TurnStartedAtUnixMS int64
}

func OpenState(dir string) (*State, error) {
	state := &State{dir: dir, data: stateData{Installations: map[string]string{}, Sessions: map[string]session{}}}
	raw, err := os.ReadFile(filepath.Join(dir, "codex-state.json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		// Reject null and wrong primitive shapes rather than resetting them.
		var top map[string]json.RawMessage
		if json.Unmarshal(raw, &top) != nil || top == nil {
			return nil, fmt.Errorf("invalid Codex state: expected object; file left unchanged")
		}
		for _, name := range []string{"installations", "sessions"} {
			if value, present := top[name]; present && (len(value) == 0 || string(value) == "null" || value[0] != '{') {
				return nil, fmt.Errorf("invalid Codex state %s; file left unchanged", name)
			}
		}
		if err := json.Unmarshal(raw, &state.data); err != nil {
			return nil, fmt.Errorf("invalid Codex state: %w; file left unchanged", err)
		}
		for name, id := range state.data.Installations {
			parsed, err := uuid.Parse(id)
			if err != nil || parsed.Version() != 4 && parsed.Version() != 7 {
				return nil, fmt.Errorf("invalid installation_id for %q; file left unchanged", name)
			}
		}
		for _, value := range state.data.Sessions {
			sid, err := uuid.Parse(value.SessionID)
			if err != nil || sid.Version() != 7 {
				return nil, fmt.Errorf("invalid session_id; file left unchanged")
			}
			wid, err := uuid.Parse(value.ContextWindowID)
			if err != nil || wid.Version() != 7 || value.CreatedMS < 0 {
				return nil, fmt.Errorf("invalid context_window_id or created_ms; file left unchanged")
			}
		}
		// Struct decoding alone cannot distinguish an absent timestamp from 0.
		if sessionsRaw, present := top["sessions"]; present {
			var sessions map[string]map[string]json.RawMessage
			if json.Unmarshal(sessionsRaw, &sessions) != nil {
				return nil, fmt.Errorf("invalid Codex sessions; file left unchanged")
			}
			for _, value := range sessions {
				timestamp, ok := value["created_ms"]
				var parsed int64
				if !ok || json.Unmarshal(timestamp, &parsed) != nil || string(timestamp) == "null" {
					return nil, fmt.Errorf("invalid session created_ms; file left unchanged")
				}
			}
		}
	}
	if state.data.Installations == nil {
		state.data.Installations = map[string]string{}
	}
	if state.data.Sessions == nil {
		state.data.Sessions = map[string]session{}
	}
	state.seed, err = os.ReadFile(filepath.Join(dir, "codex-seed.bin"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil && len(state.seed) != 32 {
		return nil, fmt.Errorf("invalid Codex seed: expected 32 bytes; file left unchanged")
	}
	if os.IsNotExist(err) && len(state.data.Sessions) > 0 {
		return nil, fmt.Errorf("Codex seed missing for existing sessions; refusing replacement")
	}
	return state, nil
}

func (s *State) ensureSeed() error {
	if s.seed != nil {
		return nil
	}
	if len(s.data.Sessions) > 0 {
		return fmt.Errorf("Codex seed missing for existing sessions; refusing replacement")
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(s.dir, "codex-seed.bin"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(seed)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	s.seed = seed
	return nil
}

func (s *State) save() error {
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	encoded, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(s.dir, ".codex-state-*.tmp")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(encoded)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, filepath.Join(s.dir, "codex-state.json"))
}

func uuid7(now time.Time) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	stamp := uint64(now.UnixMilli())
	for i := range 6 {
		raw[5-i] = byte(stamp)
		stamp >>= 8
	}
	raw[6] = raw[6]&15 | 0x70
	raw[8] = raw[8]&63 | 0x80
	return uuid.UUID(raw).String(), nil
}

func (s *State) Identity(namespace, root string, now time.Time) (Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeed(); err != nil {
		return Identity{}, err
	}
	mac := hmac.New(sha256.New, s.seed)
	_, _ = mac.Write([]byte(namespace + "\x00" + root))
	key := hex.EncodeToString(mac.Sum(nil))[:32]
	if !s.pruned {
		for key, value := range s.data.Sessions {
			if now.UnixMilli()-value.CreatedMS >= 24*time.Hour.Milliseconds() {
				delete(s.data.Sessions, key)
			}
		}
		s.pruned = true
	}
	value, exists := s.data.Sessions[key]
	if !exists {
		sid, err := uuid7(now)
		if err != nil {
			return Identity{}, err
		}
		window, err := uuid7(now)
		if err != nil {
			return Identity{}, err
		}
		value = session{SessionID: sid, ContextWindowID: window, CreatedMS: now.UnixMilli()}
		s.data.Sessions[key] = value
		if err := s.save(); err != nil {
			delete(s.data.Sessions, key)
			return Identity{}, err
		}
	}
	installation := s.data.Installations[namespace]
	parsed, _ := uuid.Parse(installation)
	if installation == "" || parsed.Version() != 4 {
		next, err := uuid.NewRandom()
		if err != nil {
			return Identity{}, err
		}
		previous := installation
		installation = next.String()
		s.data.Installations[namespace] = installation
		if err := s.save(); err != nil {
			if previous == "" {
				delete(s.data.Installations, namespace)
			} else {
				s.data.Installations[namespace] = previous
			}
			return Identity{}, err
		}
	}
	turn, err := uuid7(now)
	if err != nil {
		return Identity{}, err
	}
	return Identity{InstallationID: installation, SessionID: value.SessionID, ThreadID: value.SessionID, WindowID: value.SessionID + ":0", ContextWindowID: value.ContextWindowID, TurnID: turn, RootTurnID: turn, TurnStartedAtUnixMS: now.UnixMilli()}, nil
}

// InstallationID is read-only. Status/migration checks must never mint or
// migrate an installation anchor merely by looking at it.
func (s *State) InstallationID(namespace string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Installations[namespace]
}
