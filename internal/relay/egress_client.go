package relay

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/egress/registry"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// usesEgress reports whether a channel's traffic must leave through an
// account-bound transport instead of the shared rhttp clients.
func usesEgress(channel model.Channel) bool {
	return (channel.Persona != "" && channel.Persona != model.PersonaNone) || channel.Isolation == model.IsolationStrict
}

// resolveEgressClient pins the account-bound transport generation for one
// channel key. Every failure is local: nothing is sent upstream.
func resolveEgressClient(channel model.Channel, key model.ChannelKey) (*http.Client, func(), error) {
	reg := registry.Current()
	if reg == nil {
		return nil, nil, errors.New("egress registry is not initialized")
	}
	config, err := egressConfig(channel, key)
	if err != nil {
		return nil, nil, err
	}
	return reg.Acquire(config)
}

func egressConfig(channel model.Channel, key model.ChannelKey) (registry.Config, error) {
	persona := channel.Persona
	if persona == "" {
		persona = model.PersonaNone
	}
	config := registry.Config{
		ChannelID: channel.ID, ChannelName: channel.Name, KeyID: key.ID, KeyName: key.Name,
		AccountID: key.AccountID, Persona: persona,
	}
	if key.AccountID == 0 {
		return config, fmt.Errorf("channel %q key %q is not bound to an account", channel.Name, key.Name)
	}
	account, err := op.AccountGet(key.AccountID)
	if err != nil {
		return config, fmt.Errorf("channel %q key %q: %w", channel.Name, key.Name, err)
	}
	if config.ProxyURL, err = egressProxy(channel, account); err != nil {
		return config, err
	}

	switch persona {
	case model.PersonaNone:
		return config, nil
	case model.PersonaClaudeCode:
		config.Namespace = account.ClaudeNamespace
		config.Gate, config.Auth = channel.PersonaGate, channel.PersonaAuth
		for _, header := range channel.CustomHeader {
			if header.Op == model.CustomHeaderOpDelete {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(header.HeaderKey)) {
			case "anthropic-beta":
				config.PinnedBeta = header.HeaderValue
			case "anthropic-version":
				config.PinnedVersion = header.HeaderValue
			}
		}
	case model.PersonaCodexCLI:
		config.Namespace = account.CodexNamespace
		config.Instructions = channel.PersonaInstructions
	default:
		return config, fmt.Errorf("unsupported channel persona %q", persona)
	}

	entry, err := personaProfile(persona, channel.PersonaProfile)
	if err != nil {
		return config, fmt.Errorf("channel %q: %w", channel.Name, err)
	}
	config.ProfileID, config.CapturePath = entry.ID, entry.Capture
	config.ClientHelloHex, config.ALPN, config.Overrides = entry.ClientHelloHex, entry.ALPN, entry.Overrides
	return config, nil
}

// egressProxy resolves the exit for a persona or strict channel. Strict
// channels use only the account's own proxy and never fall back.
func egressProxy(channel model.Channel, account model.Account) (string, error) {
	if channel.Isolation == model.IsolationStrict {
		if account.ProxyURL == "" {
			return "", fmt.Errorf("account %q has no proxy; strict channels never fall back to direct or shared proxies", account.Name)
		}
		return account.ProxyURL, nil
	}
	switch {
	case !channel.Proxy:
		return "", nil
	case channel.ChannelProxy != "":
		return channel.ChannelProxy, nil
	default:
		proxyURL, err := op.SettingGetString(model.SettingKeyProxyURL)
		if err != nil {
			return "", err
		}
		if proxyURL == "" {
			return "", errors.New("proxy url is empty")
		}
		return proxyURL, nil
	}
}

func personaProfile(family, id string) (profiles.Entry, error) {
	catalog := profiles.Current()
	if catalog == nil {
		return profiles.Entry{}, errors.New("egress profile catalog is not loaded")
	}
	if id == "" {
		entry, ok := catalog.Default(family)
		if !ok {
			return entry, fmt.Errorf("no default %s profile is registered", family)
		}
		return entry, nil
	}
	entry, ok := catalog.Get(id)
	if !ok || entry.Family != family {
		return entry, fmt.Errorf("profile %q is not a registered %s profile", id, family)
	}
	return entry, nil
}
