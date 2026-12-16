package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

// TestPermanentUpstreamError 区分"重发也不会变好"的失败与可能自愈的传输失败。
// 前者一秒钟重发十次也是同一句报错, 后者才值得退避后再试一次。
func TestPermanentUpstreamError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"helper not found", fmt.Errorf("codex: start helper: %w", exec.ErrNotFound), true},
		{"exec ErrDot", fmt.Errorf("codex: start helper: %w", fmt.Errorf("%w: %q", exec.ErrDot, "codex_xport.exe")), true},
		{"file missing", fmt.Errorf("codex: start helper: %w", &os.PathError{Op: "fork/exec", Path: "codex_xport.exe", Err: os.ErrNotExist}), true},
		{"permission", fmt.Errorf("codex: start helper: %w", &os.PathError{Op: "fork/exec", Path: "codex_xport.exe", Err: os.ErrPermission}), true},
		{"local setup", markLocalSetup(errors.New("egress registry is not initialized")), true},
		{"wrapped local setup", fmt.Errorf("proxy: %w", markLocalSetup(errors.New("bad proxy"))), true},
		{"tls alert", &net.OpError{Op: "remote error", Err: tls.AlertError(40)}, true},
		{"tls record header", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, true},
		{"unknown authority", x509.UnknownAuthorityError{}, true},
		{"hostname mismatch", x509.HostnameError{Host: "api.example.test"}, true},
		{"invalid certificate", x509.CertificateInvalidError{Reason: x509.Expired}, true},
		{"connection refused", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, false},
		{"reset", errors.New("read tcp 127.0.0.1:1234->127.0.0.1:5678: wsarecv: An existing connection was forcibly closed by the remote host"), false},
		{"timeout", os.ErrDeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := permanentUpstreamError(tc.err); got != tc.want {
				t.Fatalf("permanentUpstreamError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestRetryDelayJitter 验证退避只往上抖、不缩短配置值, 且相邻两次不会总是同一个长度。
func TestRetryDelayJitter(t *testing.T) {
	if got := retryDelay(0); got != 0 {
		t.Fatalf("retryDelay(0) = %v, want 0", got)
	}
	seen := make(map[time.Duration]struct{})
	for range 32 {
		delay := retryDelay(1)
		if delay < time.Second || delay > 1500*time.Millisecond {
			t.Fatalf("retryDelay(1) = %v, want within [1s, 1.5s]", delay)
		}
		seen[delay] = struct{}{}
	}
	if len(seen) == 1 {
		t.Fatal("retryDelay produced one constant value: the cadence stays machine-like")
	}
}

// TestPickGroupItemSkipping 验证用完预算的成员不会再被选中, 哪怕它是强制成员或亲和期内的当前成员。
func TestPickGroupItemSkipping(t *testing.T) {
	group := failoverGroup(0)
	skipped := func(itemID int) bool { return itemID == 1 }
	if got := pickGroupItemSkipping(group, skipped); got.ID != 2 {
		t.Fatalf("picked %d, want the first member that still has budget", got.ID)
	}

	pinned := failoverGroup(3)
	if got := pickGroupItemSkipping(pinned, func(itemID int) bool { return itemID == 3 }); got.ID != 1 {
		t.Fatalf("pinned member without budget was still picked: %d", got.ID)
	}

	manual := model.Group{ID: 900, Mode: model.GroupModeManual, ActiveItemID: 1, RelayConfig: model.DefaultGroupRelayConfig(),
		Items: []model.GroupItem{{ID: 1, Priority: 1}, {ID: 2, Priority: 2}}}
	if got := pickGroupItemSkipping(manual, func(itemID int) bool { return itemID == 1 }); got.ID != 0 {
		t.Fatalf("manual mode picked a member without budget: %d", got.ID)
	}
}
// stormServer 每次请求都数一次, 然后不回任何响应直接掐断连接:
// 客户端拿到的是传输层错误(EOF/重置), 与助手起不来那类不可重试错误不同, 属于会重试的那一类。
func stormServer(t *testing.T, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer does not support hijacking")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(server.Close)
	return server
}

// TestForwardCapsUpstreamSendsPerRequest 复现研究里"约每秒一次、直到客户端放弃"的节拍:
// 冷却时间与重试间隔一样短时, 选路会把刚冷却的成员当成探针反复选中, 冷却过期正好赶上下一次重试。
// 修复后每个入站请求对同一成员最多发 member_max_attempts 次, 发完当场以失败收尾。
func TestForwardCapsUpstreamSendsPerRequest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		maxAttempt int
		want       int64
	}{
		{"single attempt member", 1, 1},
		{"two attempt member", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "retry.db"), false); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := op.InitCache(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(Clear)

			var hits atomic.Int64
			server := stormServer(t, &hits)

			ctx := context.Background()
			channel, err := op.ChannelCreate(&model.ChannelDetail{
				ChannelConfig: model.ChannelConfig{Name: "storm", Enabled: true, BaseURL: server.URL},
				Keys:          []model.ChannelKeyConfig{{Name: "only", Key: "key-only", Enabled: true}},
				Models:        []string{"claude-sonnet"},
				Grants:        []model.ChannelGrantConfig{{ModelName: "claude-sonnet", KeyName: "only", Protocols: model.ProtocolOpenAIChatCompletion}},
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
			config.HoldOnTotalFailure = false // Bound the whole request rather than reopening held rounds.
			config.MemberMaxAttempts = tc.maxAttempt
			// 研究实例上就是这样一组配置: 冷却与重试间隔都是 1 秒, 于是冷却一到期就被当作探针重发。
			config.MemberRetryIntervalSeconds = 1
			config.MemberCooldownSeconds = 1
			group, err := op.GroupCreate(&model.GroupCreateRequest{
				Name:        "storm-group",
				Mode:        model.GroupModeFailover,
				RelayConfig: config,
				Items:       []model.GroupItemInput{{ChannelGrantID: grantID}},
			}, ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = op.GroupDel(group.ID, ctx) })
			t.Cleanup(func() { ResetRouteState(group.ID) })

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			clientCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"`+group.Name+`","messages":[{"role":"user","content":"hi"}]}`)).WithContext(clientCtx)
			c.Request.Header.Set("Content-Type", "application/json")
			Forward(llm.APIFormatOpenAIChatCompletion)(c)

			if got := hits.Load(); got != tc.want {
				t.Fatalf("upstream received %d requests, want exactly %d", got, tc.want)
			}
			if clientCtx.Err() != nil {
				t.Fatal("the request did not end on its own: the retry loop ran until the client gave up")
			}
			if recorder.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
			}
		})
	}
}
