package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

// TestChannelInFlightCountsWhileWaitingAndDropsOnCancel 是在途计数的验收:
// 请求停在上游等待期间, 渠道与那把凭据的在途数都是 1; 客户端取消之后两者都归零。
func TestChannelInFlightCountsWhileWaitingAndDropsOnCancel(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "inflight.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)

	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		// 一直挂到客户端断开: 只有这样才有一段稳定可观测的"在途"。
		<-r.Context().Done()
	}))
	defer server.Close()

	channel, err := op.ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "inflight", Enabled: true, BaseURL: server.URL},
		Keys:          []model.ChannelKeyConfig{{Name: "only", Key: "key-only", Enabled: true}},
		Models:        []string{"claude-sonnet"},
		Grants:        []model.ChannelGrantConfig{{ModelName: "claude-sonnet", KeyName: "only", Protocols: model.ProtocolOpenAIChatCompletion}},
	}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer op.ChannelDel(channel.ID, context.Background())

	var grantID int
	for _, candidate := range op.ChannelGrantCandidates() {
		if candidate.ChannelID == channel.ID {
			grantID = candidate.ID
		}
	}
	group, err := op.GroupCreate(&model.GroupCreateRequest{
		Name:  "inflight-group",
		Mode:  model.GroupModeFailover,
		Items: []model.GroupItemInput{{ChannelGrantID: grantID}},
	}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer op.GroupDel(group.ID, context.Background())
	defer ResetRouteState(group.ID)

	clientCtx, cancelClient := context.WithCancel(context.Background())
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"`+group.Name+`","messages":[{"role":"user","content":"hi"}]}`)).WithContext(clientCtx)
	c.Request.Header.Set("Content-Type", "application/json")

	done := make(chan struct{})
	go func() {
		defer close(done)
		Forward(llm.APIFormatOpenAIChatCompletion)(c)
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream was never reached")
	}

	waitFor(t, "the in-flight counters to reach one", func() bool {
		stats := channelStatsOf(t, channel.ID)
		if stats.InFlight != 1 {
			return false
		}
		if len(stats.Keys) != 1 || stats.Keys[0].InFlight != 1 {
			return false
		}
		return stats.Keys[0].Name == "only"
	})

	cancelClient()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the cancelled request did not return")
	}

	waitFor(t, "the in-flight counters to drop back to zero", func() bool {
		stats := channelStatsOf(t, channel.ID)
		return stats.InFlight == 0 && len(stats.Keys) == 1 && stats.Keys[0].InFlight == 0
	})
}