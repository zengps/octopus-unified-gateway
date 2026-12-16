package op

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func defaultChannelConfig(config model.ChannelConfig) model.ChannelConfig {
	if config.Persona == "" {
		config.Persona = model.PersonaNone
	}
	if config.Isolation == "" {
		config.Isolation = model.IsolationStandard
	}
	if config.PersonaGate == "" {
		config.PersonaGate = model.PersonaGateBasic
	}
	if config.PersonaAuth == "" {
		config.PersonaAuth = model.PersonaAuthXAPIKey
	}
	if config.PersonaInstructions == "" {
		config.PersonaInstructions = model.PersonaInstructionsTop
	}
	if config.BodyOperations == nil {
		config.BodyOperations = []model.BodyOperation{}
	}
	// 额度规则恒为数组: 读侧承诺不为 null, 编辑表单无需各自兜底。
	if config.QuotaRules == nil {
		config.QuotaRules = []model.QuotaRule{}
	}
	return config
}

// ChannelList assembles key snapshots from the same caches used by forwarding.
// Channel rows themselves do not preload Keys.
func ChannelList() []model.Channel {
	channels := make([]model.Channel, 0, channelCache.Len())
	keys := make(map[int][]model.ChannelKey)
	for _, key := range channelKeyCache.GetAll() {
		keys[key.ChannelID] = append(keys[key.ChannelID], key)
	}
	for _, channel := range channelCache.GetAll() {
		channel.ChannelConfig = defaultChannelConfig(channel.ChannelConfig)
		channel.Keys = keys[channel.ID]
		channels = append(channels, channel)
	}
	sort.Slice(channels, func(i, j int) bool { return channels[i].ID < channels[j].ID })
	return channels
}

// ChannelNeedsAccount is the shared protected-channel predicate. Callers use
// normalized persona/isolation values, as provided by ChannelList or save validation.
func ChannelNeedsAccount(persona, isolation string) bool {
	return persona != model.PersonaNone || isolation == model.IsolationStrict
}

// StrictAccountProxyMissing reports the strict binding rule without database access.
func StrictAccountProxyMissing(isolation, proxyURL string) bool {
	return isolation == model.IsolationStrict && proxyURL == ""
}

// PersonaProfileMatches is shared by save validation and read-only diagnostics.
func PersonaProfileMatches(persona, family string, registered bool) bool {
	return registered && family == persona
}

func validatePersona(detail *model.ChannelDetail) error {
	switch detail.Persona {
	case model.PersonaNone, model.PersonaClaudeCode, model.PersonaCodexCLI:
	default:
		return fmt.Errorf("invalid persona %q", detail.Persona)
	}
	switch detail.Isolation {
	case model.IsolationStandard, model.IsolationStrict:
	default:
		return fmt.Errorf("invalid isolation %q", detail.Isolation)
	}
	switch detail.PersonaGate {
	case "basic", "any", "ag":
	default:
		return fmt.Errorf("invalid persona_gate %q", detail.PersonaGate)
	}
	switch detail.PersonaAuth {
	case "x-api-key", "bearer":
	default:
		return fmt.Errorf("invalid persona_auth %q", detail.PersonaAuth)
	}
	switch detail.PersonaInstructions {
	case "top", "fold":
	default:
		return fmt.Errorf("invalid persona_instructions %q", detail.PersonaInstructions)
	}
	for i, op := range detail.BodyOperations {
		switch op.Op {
		case "set", "delete", "array_prepend":
		default:
			return fmt.Errorf("body operation %d has invalid op %q", i, op.Op)
		}
		if strings.TrimSpace(op.Path) == "" {
			return fmt.Errorf("body operation %d requires a path", i)
		}
		if strings.Contains(op.Value, "{{") {
			return fmt.Errorf("body operation %d must not contain a template", i)
		}
	}
	if detail.Persona != model.PersonaNone {
		required := model.ProtocolAnthropicMessage
		if detail.Persona == model.PersonaCodexCLI {
			required = model.ProtocolOpenAIResponse
		}
		for _, grant := range detail.Grants {
			if grant.Protocols&required == 0 {
				return fmt.Errorf("channel %q grant %q/%q must include protocol %d for %s", detail.Name, grant.ModelName, grant.KeyName, required, detail.Persona)
			}
			if grant.Protocols&model.ProtocolOpenAIImage != 0 {
				return fmt.Errorf("channel %q persona grants must not include image protocol", detail.Name)
			}
		}
		if detail.PersonaProfile != "" {
			catalog := profiles.Current()
			if catalog == nil {
				return fmt.Errorf("persona profile catalog is not loaded")
			}
			entry, ok := catalog.Get(detail.PersonaProfile)
			if !PersonaProfileMatches(detail.Persona, entry.Family, ok) {
				return fmt.Errorf("profile %q is not a registered %s profile", detail.PersonaProfile, detail.Persona)
			}
		}
		for _, header := range detail.CustomHeader {
			name := strings.ToLower(strings.TrimSpace(header.HeaderKey))
			generated := name == "user-agent" || name == "x-app" || name == "originator" || name == "session-id" || name == "thread-id" || name == "x-client-request-id" || name == "anthropic-dangerous-direct-browser-access" || strings.HasPrefix(name, "x-stainless-") || strings.HasPrefix(name, "x-codex-") || strings.HasPrefix(name, "x-openai-")
			if name == "anthropic-beta" || name == "anthropic-version" {
				generated = detail.Persona != model.PersonaClaudeCode
			}
			if generated {
				return fmt.Errorf("custom header %q is generated by persona %q", header.HeaderKey, detail.Persona)
			}
		}
	}
	// Normalize irrelevant fields only after validating enums, so misspellings
	// cannot be hidden by switching the selected family.
	if detail.Persona != model.PersonaClaudeCode {
		detail.PersonaGate = "basic"
		detail.PersonaAuth = "x-api-key"
	}
	if detail.Persona != model.PersonaCodexCLI {
		detail.PersonaInstructions = "top"
	}
	if detail.Persona == model.PersonaNone {
		detail.PersonaProfile = ""
	}
	return nil
}

func prepareChannelSave(tx *gorm.DB, detail *model.ChannelDetail) error {
	if err := validatePersona(detail); err != nil {
		return err
	}
	if err := preserveAccountBindings(tx, detail); err != nil {
		return err
	}
	if detail.Persona != model.PersonaNone && detail.Isolation == model.IsolationStandard {
		parsed, err := url.Parse(detail.BaseURL)
		if err != nil || parsed.Hostname() == "" {
			return fmt.Errorf("persona channel base_url must have a host")
		}
		for i := range detail.Keys {
			key := &detail.Keys[i]
			if key.AccountID != 0 {
				continue
			}
			base := detail.Name + "/" + key.Name
			name := base
			for suffix := 2; ; suffix++ {
				var count int64
				if err := tx.Model(&model.Account{}).Where("name = ?", name).Count(&count).Error; err != nil {
					return err
				}
				if count == 0 {
					break
				}
				name = fmt.Sprintf("%s/%d", base, suffix)
			}
			account := model.Account{Name: name, Site: parsed.Hostname()}
			if err := accountCreateTx(tx, &account); err != nil {
				return err
			}
			key.AccountID = account.ID
		}
	}
	return validateAccountBindings(tx, detail)
}

func preserveAccountBindings(tx *gorm.DB, detail *model.ChannelDetail) error {
	if detail.ID == 0 {
		return nil
	}
	var existing []model.ChannelKey
	if err := tx.Where("channel_id = ?", detail.ID).Find(&existing).Error; err != nil {
		return err
	}
	byName := make(map[string]model.ChannelKey, len(existing))
	byValue := make(map[string][]model.ChannelKey, len(existing))
	for _, key := range existing {
		byName[key.Name] = key
		byValue[key.Key] = append(byValue[key.Key], key)
	}
	for i := range detail.Keys {
		key := &detail.Keys[i]
		if key.AccountID != 0 {
			continue
		}
		if previous, ok := byName[key.Name]; ok {
			key.AccountID = previous.AccountID
			continue
		}
		if matches := byValue[key.Key]; key.Key != "" && len(matches) == 1 {
			key.AccountID = matches[0].AccountID
		}
	}
	return nil
}

func validateAccountBindings(tx *gorm.DB, detail *model.ChannelDetail) error {
	protected := ChannelNeedsAccount(detail.Persona, detail.Isolation)
	local := make(map[string]int)
	for _, key := range detail.Keys {
		if detail.Isolation == model.IsolationStrict && key.AccountID == 0 {
			return fmt.Errorf("strict channel key %q must bind an account with an exit proxy", key.Name)
		}
		var account model.Account
		if key.AccountID != 0 {
			if err := tx.First(&account, key.AccountID).Error; err != nil {
				return fmt.Errorf("key %q references missing account %d", key.Name, key.AccountID)
			}
			if StrictAccountProxyMissing(detail.Isolation, account.ProxyURL) {
				return fmt.Errorf("strict channel account %q must have proxy_url", account.Name)
			}
		}
		if detail.Persona == model.PersonaCodexCLI {
			proxy := detail.ChannelProxy
			if detail.Isolation == model.IsolationStrict {
				proxy = account.ProxyURL
			}
			if proxy != "" {
				parsed, err := url.Parse(proxy)
				if err != nil || parsed.Scheme != "http" || parsed.Host == "" {
					return fmt.Errorf("codex-cli requires an empty or http:// exit proxy for key %q", key.Name)
				}
			}
		}
		if !protected || key.Key == "" {
			continue
		}
		if prior, ok := local[key.Key]; ok && prior != key.AccountID {
			return fmt.Errorf("channel %q binds the same key to different accounts", detail.Name)
		}
		local[key.Key] = key.AccountID
		// 同一把 key 分到同一站的几条渠道, 各给一个账号是站点本就有的用法(AxonHub 按模型拆渠道);
		// 账号记录的是出口与身份, 跨站共用 anyway 不构成关联 —— 这里只在同一站内拒绝,
		// 且同站同账号的重复绑定不算冲突。
	}
	return nil
}
