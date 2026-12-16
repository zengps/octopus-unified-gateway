package codex

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCodexStatePreservesMigratedSessionUntilRequestCreatesIdentity(t *testing.T) {
	dir := t.TempDir()
	seed := bytes.Repeat([]byte{0x42}, 32)
	if err := os.WriteFile(filepath.Join(dir, "codex-seed.bin"), seed, 0600); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, seed)
	_, _ = mac.Write([]byte("old-owner\x00conversation"))
	key := hex.EncodeToString(mac.Sum(nil))[:32]
	now := time.UnixMilli(1_800_000_000_000)
	sid := "01800000-0001-7000-8000-000000000001"
	window := "01800000-0001-7000-8000-000000000002"
	legacy := "01800000-0001-7000-8000-000000000003"
	raw, err := json.Marshal(stateData{Installations: map[string]string{"old-owner": legacy}, Sessions: map[string]session{key: {SessionID: sid, ContextWindowID: window, CreatedMS: now.UnixMilli()}}})
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(dir, "codex-state.json")
	if err := os.WriteFile(filename, raw, 0600); err != nil {
		t.Fatal(err)
	}
	state, err := OpenState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := state.InstallationID("old-owner"); got != legacy {
		t.Fatal("read-only lookup migrated an installation anchor")
	}
	after, err := os.ReadFile(filename)
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatal("opening state or looking up identity rewrote the state file")
	}
	identity, err := state.Identity("old-owner", "conversation", now)
	if err != nil {
		t.Fatal(err)
	}
	if identity.SessionID != sid || identity.ThreadID != sid || identity.ContextWindowID != window || identity.WindowID != sid+":0" {
		t.Fatalf("migration changed existing session: %+v", identity)
	}
	installation, err := uuid.Parse(identity.InstallationID)
	if err != nil || installation.Version() != 4 || identity.InstallationID == legacy {
		t.Fatal("identity-creating request did not migrate legacy installation to v4")
	}
	turn, err := uuid.Parse(identity.TurnID)
	if err != nil || turn.Version() != 7 || identity.RootTurnID != identity.TurnID {
		t.Fatal("turn identity mismatch")
	}
	second, err := state.Identity("old-owner", "conversation", now.Add(time.Second))
	if err != nil || second.InstallationID != identity.InstallationID || second.SessionID != sid || second.TurnID == identity.TurnID {
		t.Fatalf("turns did not preserve session and installation: %+v %v", second, err)
	}
	reopened, err := OpenState(dir)
	if err != nil {
		t.Fatal(err)
	}
	third, err := reopened.Identity("old-owner", "conversation", now.Add(2*time.Second))
	if err != nil || third.SessionID != sid || third.InstallationID != identity.InstallationID {
		t.Fatal("restart rotated identity")
	}
	other, err := state.Identity("different-owner", "conversation", now)
	if err != nil || other.InstallationID == identity.InstallationID || other.SessionID == sid {
		t.Fatal("different logical accounts shared identity")
	}
}

func TestCodexStateRefusesCorruptionAndMissingSeedWithoutReset(t *testing.T) {
	cases := []string{`null`, `[]`, `{"installations":null}`, `{"sessions":[]}`, `{"installations":{"a":"not-a-uuid"}}`,
		`{"sessions":{"a":{"session_id":"01800000-0001-7000-8000-000000000001","context_window_id":"01800000-0001-7000-8000-000000000002"}}}`,
		`{"sessions":{"a":{"session_id":"01800000-0001-7000-8000-000000000001","context_window_id":"01800000-0001-7000-8000-000000000002","created_ms":1.0}}}`,
		`{"sessions":{"a":{"session_id":"01800000-0001-7000-8000-000000000001","context_window_id":"01800000-0001-7000-8000-000000000002","created_ms":0}}}`}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			dir := t.TempDir()
			name := filepath.Join(dir, "codex-state.json")
			if err := os.WriteFile(name, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenState(dir); err == nil {
				t.Fatal("invalid state or missing session seed was accepted")
			}
			after, err := os.ReadFile(name)
			if err != nil || string(after) != raw {
				t.Fatal("refusal modified the state file")
			}
			if _, err := os.Stat(filepath.Join(dir, "codex-seed.bin")); !os.IsNotExist(err) {
				t.Fatal("refusal minted a replacement seed")
			}
		})
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex-seed.bin"), []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenState(dir); err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("corrupt seed accepted: %v", err)
	}
}

func TestCodexSeedIsCreatedOnlyByIdentityRequest(t *testing.T) {
	dir := t.TempDir()
	state, err := OpenState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if state.InstallationID("uninitialized") != "" {
		t.Fatal("read invented an anchor")
	}
	if _, err := os.Stat(filepath.Join(dir, "codex-seed.bin")); !os.IsNotExist(err) {
		t.Fatal("opening empty state created a seed")
	}
	if _, err := state.Identity("first-account", "root", time.UnixMilli(1_800_000_000_000)); err != nil {
		t.Fatal(err)
	}
	seed, err := os.ReadFile(filepath.Join(dir, "codex-seed.bin"))
	if err != nil || len(seed) != 32 {
		t.Fatal("first request did not persist a 32-byte seed")
	}
}
