package registry

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/egress"
	"github.com/bestruirui/octopus/internal/egress/claude"
	"github.com/bestruirui/octopus/internal/egress/codex"
	"github.com/bestruirui/octopus/internal/egress/wire"
)

// PersonaFactory lazily opens the family state. A fresh no-persona install does
// not need a profile catalog, helper or identity seed.
func PersonaFactory(stateDir, helper string) Factory {
	var mu sync.Mutex
	var seed *claude.Seed
	var state *codex.State
	return func(config Config) (egress.Transport, error) {
		switch config.Persona {
		case "", "none":
			return newPlain(config)
		case egress.KindClaudeCode:
			if config.Namespace == "" {
				return nil, fmt.Errorf("account %d has no Claude namespace", config.AccountID)
			}
			profile, err := claude.LoadProfile(config.CapturePath)
			if err != nil {
				return nil, fmt.Errorf("Claude profile %q: %w", config.ProfileID, err)
			}
			hello, err := hex.DecodeString(config.ClientHelloHex)
			if err != nil || len(hello) == 0 {
				return nil, fmt.Errorf("Claude profile %q has no valid ClientHello", config.ProfileID)
			}
			mu.Lock()
			if seed == nil {
				seed, err = claude.LoadOrCreateSeed(filepath.Join(stateDir, "claude-seed.bin"))
			}
			identity := seed
			mu.Unlock()
			if err != nil {
				return nil, err
			}
			sender, err := wire.New(wire.Config{ClientHello: hello, ALPN: config.ALPN, ProxyURL: config.ProxyURL,
				DialTimeout: 15 * time.Second, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 1800 * time.Second,
				IdleReadTimeout: 1800 * time.Second, MaxIdleConns: 8, IdleConnTimeout: 90 * time.Second})
			if err != nil {
				return nil, err
			}
			transport, err := claude.New(claude.Options{Profile: profile, Seed: identity, Namespace: config.Namespace,
				Gate: config.Gate, Auth: config.Auth, PinnedBeta: config.PinnedBeta, PinnedVersion: config.PinnedVersion,
				Sender: sender, AccountID: config.AccountID, ProfileID: config.ProfileID, Proxy: RedactProxy(config.ProxyURL), Events: egress.NewRing(100)})
			if err != nil {
				sender.CloseIdleConnections()
			}
			return transport, err
		case egress.KindCodexCLI:
			if runtime.GOOS != "windows" {
				return nil, fmt.Errorf("codex-cli persona requires Windows SChannel")
			}
			if config.Namespace == "" {
				return nil, fmt.Errorf("account %d has no Codex namespace", config.AccountID)
			}
			info, err := os.Stat(helper)
			if err != nil || info.IsDir() {
				return nil, fmt.Errorf("codex-cli helper is unavailable: %s", helper)
			}
			profile, err := codex.LoadProfile(config.CapturePath, config.Overrides)
			if err != nil {
				return nil, fmt.Errorf("Codex profile %q: %w", config.ProfileID, err)
			}
			mu.Lock()
			if state == nil {
				state, err = codex.OpenState(stateDir)
			}
			identity := state
			mu.Unlock()
			if err != nil {
				return nil, err
			}
			return codex.New(codex.Options{Profile: profile, State: identity, Namespace: config.Namespace,
				Instructions: config.Instructions, ProxyURL: config.ProxyURL, HelperPath: helper,
				AccountID: config.AccountID, ProfileID: config.ProfileID, Events: egress.NewRing(100)})
		default:
			return nil, fmt.Errorf("unsupported channel persona %q", config.Persona)
		}
	}
}
