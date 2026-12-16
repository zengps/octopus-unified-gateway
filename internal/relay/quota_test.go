package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

// channelStatsOf 取单个渠道的统计项; 列表响应同时是渠道列表, 故这里就是界面上看到的形状。
func channelStatsOf(t *testing.T, channelID int) model.ChannelStats {
	t.Helper()
	for _, channel := range op.ChannelStatsList() {
		if channel.ChannelID == channelID {
			return channel
		}
	}
	t.Fatalf("channel %d missing from the stats list", channelID)
	return model.ChannelStats{}
}

// waitFor 轮询等待一个异步收尾完成; 进程内的在途计数与健康格都在请求收尾后异步归并。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// quotaTestChannel 建一个带额度规则预设的单凭据渠道, 并把它的唯一授权挂进同一分组。
func quotaTestChannel(t *testing.T, baseURL string) (int, string) {
	t.Helper()
	ctx := context.Background()
	channel, err := op.ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:       "agent-router",
			Enabled:    true,
			BaseURL:    baseURL,
			QuotaRules: model.QuotaRulePresets()[0].Rules,
		},
		Keys:   []model.ChannelKeyConfig{{Name: "primary", Key: "key-primary", Enabled: true}},
		Models: []string{"claude-sonnet"},
		Grants: []model.ChannelGrantConfig{{ModelName: "claude-sonnet", KeyName: "primary", Protocols: model.ProtocolOpenAIChatCompletion}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, ctx) })

	var grantID int
	for _, candidate := range op.ChannelGrantCandidates() {
		if candidate.ChannelID == channel.ID {
			grantID = candidate.ID
		}
	}
	config := model.DefaultGroupRelayConfig()
	config.HoldOnTotalFailure = false // This test requires the old finite rejection path.
	// 选不出目标的轮次之间只等一秒: 本用例只关心额度规则是否落地, 不关心退避时长。
	config.MemberRetryIntervalSeconds = 1
	group, err := op.GroupCreate(&model.GroupCreateRequest{
		Name:        "quota-" + channel.Name,
		Mode:        model.GroupModeFailover,
		RelayConfig: config,
		Items:       []model.GroupItemInput{{ChannelGrantID: grantID}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.GroupDel(group.ID, ctx) })
	t.Cleanup(func() { ResetRouteState(group.ID) })
	return channel.ID, group.Name
}

// TestForwardDisablesKeyOnQuotaExhaustion 是额度规则的端到端验收:
// 上游按 402 报出额度池耗尽时, 这一把凭据被自动停用并记下原因, 请求不会拿同一把 key 再撞一次。
func TestForwardDisablesKeyOnQuotaExhaustion(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "quota.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)

	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"message":"Budget pool quota has been exhausted, top up at /billing"}}`))
	}))
	defer server.Close()

	channelID, groupName := quotaTestChannel(t, server.URL)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"`+groupName+`","messages":[{"role":"user","content":"hi"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	Forward(llm.APIFormatOpenAIChatCompletion)(c)

	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream received %d requests, want exactly 1: the disabled key must not be retried", got)
	}
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}

	stats := channelStatsOf(t, channelID)
	if len(stats.Keys) != 1 {
		t.Fatalf("keys = %+v", stats.Keys)
	}
	key := stats.Keys[0]
	if key.Enabled {
		t.Fatal("the key that reported quota exhaustion is still enabled")
	}
	if !strings.Contains(key.AutoDisabledReason, "402") || !strings.Contains(key.AutoDisabledReason, "Budget pool quota has been exhausted") {
		t.Fatalf("auto-disable reason = %q", key.AutoDisabledReason)
	}
	if key.AutoDisabledAt == nil {
		t.Fatal("auto-disable time was not recorded")
	}
	if stats.InFlight != 0 || key.InFlight != 0 {
		t.Fatalf("in-flight did not return to zero: channel=%d key=%d", stats.InFlight, key.InFlight)
	}
	// 这一轮失败也应当落进健康格: 额度耗尽是一次真实的上游失败, 不是客户端取消。
	newest := stats.Health[len(stats.Health)-1]
	if newest.Total != 1 || newest.Success != 0 {
		t.Fatalf("health bucket = %+v, want one failed request", newest)
	}
}

// TestForwardKeepsKeyOnTransientQuotaServiceError 是预设的另一半:
// 上游回 "Quota service is temporarily unavailable" 只是抖动, 不许因此停用凭据。
func TestForwardKeepsKeyOnTransientQuotaServiceError(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "quota-transient.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"message":"Quota service is temporarily unavailable"}}`))
	}))
	defer server.Close()

	channelID, groupName := quotaTestChannel(t, server.URL)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"`+groupName+`","messages":[{"role":"user","content":"hi"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	Forward(llm.APIFormatOpenAIChatCompletion)(c)

	stats := channelStatsOf(t, channelID)
	if len(stats.Keys) != 1 || !stats.Keys[0].Enabled {
		t.Fatalf("a transient quota service error disabled the key: %+v", stats.Keys)
	}
	if stats.Keys[0].AutoDisabledReason != "" {
		t.Fatalf("auto-disable reason = %q", stats.Keys[0].AutoDisabledReason)
	}
}