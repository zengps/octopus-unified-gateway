package op

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/utils/cache"
	"gorm.io/gorm"
)

var accountCache = cache.New[int, model.Account](16)
var accountWriteMu sync.Mutex
var ErrAccountNotFound = errors.New("account not found")

func AccountGet(id int) (model.Account, error) {
	account, ok := accountCache.Get(id)
	if !ok {
		return model.Account{}, ErrAccountNotFound
	}
	return account, nil
}
func AccountList() []model.Account {
	out := make([]model.Account, 0, accountCache.Len())
	for _, account := range accountCache.GetAll() {
		out = append(out, account)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func accountNamespace() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}
func normalizeAccount(account *model.Account) error {
	account.Name = strings.TrimSpace(account.Name)
	account.Site = strings.TrimSpace(account.Site)
	account.ProxyURL = strings.TrimSpace(account.ProxyURL)
	if account.Name == "" {
		return fmt.Errorf("account name is required")
	}
	if account.ProxyURL != "" {
		parsed, err := url.Parse(account.ProxyURL)
		if err != nil || parsed.Hostname() == "" {
			return fmt.Errorf("account proxy_url must have a valid host")
		}
		switch parsed.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return fmt.Errorf("account proxy_url scheme must be http, https, socks5 or socks5h")
		}
	}
	return nil
}
func accountCreateTx(tx *gorm.DB, account *model.Account) error {
	if err := normalizeAccount(account); err != nil {
		return err
	}
	if account.ClaudeNamespace == "" && account.CodexNamespace == "" {
		namespace, err := accountNamespace()
		if err != nil {
			return err
		}
		account.ClaudeNamespace = namespace
		account.CodexNamespace = namespace
	} else {
		if account.ClaudeNamespace == "" {
			value, err := accountNamespace()
			if err != nil {
				return err
			}
			account.ClaudeNamespace = value
		}
		if account.CodexNamespace == "" {
			value, err := accountNamespace()
			if err != nil {
				return err
			}
			account.CodexNamespace = value
		}
	}
	return tx.Create(account).Error
}
func AccountCreate(account *model.Account, ctx context.Context) error {
	accountWriteMu.Lock()
	defer accountWriteMu.Unlock()
	if account == nil {
		return fmt.Errorf("account is required")
	}
	account.ID = 0
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error { return accountCreateTx(tx, account) }); err != nil {
		return err
	}
	accountCache.Set(account.ID, *account)
	return nil
}
func AccountUpdate(account *model.Account, ctx context.Context) error {
	accountWriteMu.Lock()
	defer accountWriteMu.Unlock()
	if account == nil {
		return fmt.Errorf("account is required")
	}
	if err := normalizeAccount(account); err != nil {
		return err
	}
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var old model.Account
		if err := tx.First(&old, account.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAccountNotFound
			}
			return err
		}
		if account.ClaudeNamespace != "" && account.ClaudeNamespace != old.ClaudeNamespace || account.CodexNamespace != "" && account.CodexNamespace != old.CodexNamespace {
			return fmt.Errorf("account namespaces are immutable")
		}
		account.ClaudeNamespace = old.ClaudeNamespace
		account.CodexNamespace = old.CodexNamespace
		// An account edit must not invalidate channels already saved as strict
		// or give a Codex helper a proxy protocol it cannot use.
		var channels []model.Channel
		if err := tx.Model(&model.Channel{}).Joins("JOIN channel_keys AS k ON k.channel_id = channels.id").Where("k.account_id = ?", account.ID).Find(&channels).Error; err != nil {
			return err
		}
		for _, channel := range channels {
			if channel.Isolation == model.IsolationStrict {
				if account.ProxyURL == "" {
					return fmt.Errorf("strict channel %q requires this account's proxy_url", channel.Name)
				}
				if channel.Persona == model.PersonaCodexCLI {
					proxy, _ := url.Parse(account.ProxyURL)
					if proxy.Scheme != "http" {
						return fmt.Errorf("codex-cli channel %q requires an http:// account proxy", channel.Name)
					}
				}
			}
		}
		return tx.Model(&old).Select("name", "site", "proxy_url", "remark").Updates(account).Error
	})
	if err == nil {
		accountCache.Set(account.ID, *account)
	}
	return err
}
func AccountDel(id int, ctx context.Context) error {
	accountWriteMu.Lock()
	defer accountWriteMu.Unlock()
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.ChannelKey{}).Where("account_id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("account is referenced by %d channel keys", count)
		}
		result := tx.Delete(&model.Account{}, id)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrAccountNotFound
		}
		return nil
	})
	if err == nil {
		accountCache.Del(id)
	}
	return err
}
func accountRefreshCache(ctx context.Context) error {
	var accounts []model.Account
	if err := db.GetDB().WithContext(ctx).Find(&accounts).Error; err != nil {
		return err
	}
	accountCache.Clear()
	for _, account := range accounts {
		accountCache.Set(account.ID, account)
	}
	return nil
}
