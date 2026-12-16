package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/egress/plainstats"
	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/egress/registry"
	"github.com/bestruirui/octopus/internal/egress/wire"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/rhttp"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/egress").Use(middleware.Auth()).Use(middleware.RequireJSON()).
		AddRoute(router.NewRoute("/profiles", http.MethodGet).Handle(listEgressProfiles)).
		AddRoute(router.NewRoute("/status", http.MethodGet).Handle(egressStatus)).
		AddRoute(router.NewRoute("/check-exit", http.MethodPost).Handle(checkEgressExit))
}

func listEgressProfiles(c *gin.Context) {
	catalog := profiles.Current()
	if catalog == nil {
		resp.Error(c, http.StatusServiceUnavailable, "egress profile catalog is not loaded")
		return
	}
	entries := catalog.List()
	out := make([]gin.H, 0, len(entries))
	for _, entry := range entries {
		// The fingerprint is computed from the stored capture, so the catalog
		// shows the same JA3/JA4 the account row does.
		item := gin.H{"id": entry.ID, "family": entry.Family, "source": entry.Source, "alpn": entry.ALPN, "default": entry.Default, "user_agent": egressProfileUserAgent(entry)}
		if fingerprinted, err := wire.FingerprintHex(entry.ClientHelloHex); err == nil {
			item["ja3"], item["ja3_string"], item["ja4"] = fingerprinted.JA3, fingerprinted.JA3String, fingerprinted.JA4
			if len(entry.ALPN) == 0 {
				// ALPN is the transport's setting; only an empty one falls back
				// to what the capture offered.
				item["alpn"] = fingerprinted.ALPN
			}
		}
		out = append(out, item)
	}
	resp.Success(c, out)
}
func egressStatus(c *gin.Context) {
	reg := registry.Current()
	channels := op.ChannelList()
	active := make(map[[2]int]bool)
	for _, channel := range channels {
		if !channel.Enabled {
			continue
		}
		for _, key := range channel.Keys {
			if key.Enabled {
				active[[2]int{channel.ID, key.ID}] = true
			}
		}
	}
	transports := []registry.Entry{}
	if reg != nil {
		reg.Retain(func(channelID, keyID int) bool { return active[[2]int{channelID, keyID}] })
		transports = reg.Status()
	}
	accounts, observations, now := op.AccountList(), snapshotEgressExits(), time.Now()
	checks := egressChecksFor(accounts, channels, egressCurrentProfileView(), observations, reg != nil, now)
	// The global proxy setting decides the exit of plain channels that use it;
	// an unreadable setting leaves the cell empty rather than reporting direct.
	globalProxy, _ := op.SettingGetString(model.SettingKeyProxyURL)
	resp.Success(c, gin.H{
		"transports": transports,
		"accounts":   egressAccountViews(accounts, channels, transports, observations, newEgressIdentitySource(egressStateDir), now),
		"plain":      egressPlainViews(channels, accounts, globalProxy),
		"stacks":     gin.H{"go": plainstats.GoCapture(), "codex": plainstats.HelperCapture()},
		"checks":     checks,
		"worst":      egressWorst(checks),
	})
}

type exitResult struct {
	AccountID  int    `json:"account_id"`
	Proxy      string `json:"proxy"`
	IP         string `json:"ip"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error"`
}

// This is a manual administration action. Status polling never invokes it.
func checkEgressExit(c *gin.Context) {
	var request struct {
		AccountID int `json:"account_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	account, err := op.AccountGet(request.AccountID)
	if err != nil {
		resp.Error(c, http.StatusNotFound, err.Error())
		return
	}
	if account.ProxyURL == "" {
		resp.Error(c, http.StatusBadRequest, "account has no exit proxy")
		return
	}
	probeURL, err := op.SettingGetString(model.SettingKeyEgressExitProbeURL)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	started := time.Now()
	result := exitResult{AccountID: account.ID, Proxy: registry.RedactProxy(account.ProxyURL)}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	result.IP, err = accountExitIP(ctx, account.ProxyURL, probeURL)
	result.DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		result.Error = err.Error()
	}
	recordEgressExit(account.ID, result.Proxy, result.IP, result.DurationMS, err)
	resp.Success(c, result)
}

func accountExitIP(ctx context.Context, proxyURL, probeURL string) (string, error) {
	client, err := rhttp.New(proxyURL)
	if err != nil {
		return "", fmt.Errorf("invalid account exit proxy")
	}
	defer client.CloseIdleConnections()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return "", fmt.Errorf("invalid exit probe URL")
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("account exit probe failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("exit probe returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil {
		return "", fmt.Errorf("read exit probe response failed")
	}
	if len(body) > 4096 {
		return "", fmt.Errorf("exit probe response exceeds 4096 bytes")
	}
	ip := strings.TrimSpace(string(body))
	if strings.HasPrefix(ip, "{") {
		var data struct {
			IP string `json:"ip"`
		}
		if json.Unmarshal(body, &data) == nil {
			ip = strings.TrimSpace(data.IP)
		}
	}
	if net.ParseIP(ip) == nil {
		return "", fmt.Errorf("exit probe did not return an IP address")
	}
	return ip, nil
}
