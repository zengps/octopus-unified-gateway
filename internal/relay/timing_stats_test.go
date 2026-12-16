package relay

import (
	"context"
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

// TestRelaySuccessRecordsTimingAndPersists 是"平均首字 / 平均总耗时恒为 —"那条反馈的回归面:
// 一次成功转发必须让渠道、渠道模型、全局与当日统计各多一个计时样本, 首字与总耗时都有值,
// 而且这些字段在落库再重新装载缓存之后仍在 —— 只累加不落库, 重启后界面同样只剩"—"。
func TestRelaySuccessRecordsTimingAndPersists(t *testing.T) {
	for _, tc := range []struct {
		name      string
		streaming bool
	}{
		{"non-streaming", false},
		{"streaming", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "timing.db"), false); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := op.InitCache(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(Clear)

			// 上游先停一会再作答: 让首字与总耗时都明确大于 0, 断言才区分得出"记了"与"没记"。
			const upstreamDelay = 20 * time.Millisecond
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(upstreamDelay)
				if tc.streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(conversionTestStream(llm.APIFormatOpenAIChatCompletion, false, true)))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(conversionTestJSON(conversionTestResponse(llm.APIFormatOpenAIChatCompletion, false)))
			}))
			defer server.Close()

			ctx := context.Background()
			channel, err := op.ChannelCreate(&model.ChannelDetail{
				ChannelConfig: model.ChannelConfig{Name: "timed", Enabled: true, BaseURL: server.URL},
				Keys:          []model.ChannelKeyConfig{{Name: "only", Key: "key-only", Enabled: true}},
				Models:        []string{"timed-model"},
				Grants:        []model.ChannelGrantConfig{{ModelName: "timed-model", KeyName: "only", Protocols: model.ProtocolOpenAIChatCompletion}},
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
			group, err := op.GroupCreate(&model.GroupCreateRequest{
				Name:  "timed-group",
				Mode:  model.GroupModeFailover,
				Items: []model.GroupItemInput{{ChannelGrantID: grantID}},
			}, ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = op.GroupDel(group.ID, ctx) })
			t.Cleanup(func() { ResetRouteState(group.ID) })

			body := `{"model":"` + group.Name + `","messages":[{"role":"user","content":"hi"}]`
			if tc.streaming {
				body += `,"stream":true`
			}
			body += `}`
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			Forward(llm.APIFormatOpenAIChatCompletion)(c)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}

			// assertTimed 在四个落点各查一次: 渠道, 渠道模型, 全局累计, 以及首页按周期切换用的当日明细。
			assertTimed := func(stage string) {
				t.Helper()
				stats := channelStatsOf(t, channel.ID)
				checkTimed(t, stage+" channel", stats.StatsMetrics)
				if len(stats.Models) != 1 {
					t.Fatalf("%s: models = %+v", stage, stats.Models)
				}
				checkTimed(t, stage+" channel model", stats.Models[0].StatsMetrics)
				checkTimed(t, stage+" total", op.StatsTotalGet().StatsMetrics)
				periodic, err := op.ChannelStatsListSince(ctx, time.Now().Format("20060102"))
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range periodic {
					if item.ChannelID == channel.ID {
						checkTimed(t, stage+" channel daily", item.StatsMetrics)
						checkTimed(t, stage+" channel model daily", item.Models[0].StatsMetrics)
					}
				}
			}

			assertTimed("in memory")
			// 落库后整份缓存从库里重新装载: 只有真正写进了库的字段才能挺过这一步。
			if err := op.SaveCache(); err != nil {
				t.Fatal(err)
			}
			if err := op.InitCache(); err != nil {
				t.Fatal(err)
			}
			assertTimed("after reload")
		})
	}
}

// checkTimed 断言一处统计恰好带着这一次成功请求的计时样本: 首字与总耗时都有值, 且首字不晚于总耗时。
func checkTimed(t *testing.T, scope string, metrics model.StatsMetrics) {
	t.Helper()
	if metrics.RequestSuccess != 1 || metrics.TimedRequests != 1 {
		t.Fatalf("%s: success=%d timed=%d, want one timed success", scope, metrics.RequestSuccess, metrics.TimedRequests)
	}
	if metrics.FirstTokenTime <= 0 || metrics.TotalTime < metrics.FirstTokenTime {
		t.Fatalf("%s: first_token_time=%d total_time=%d, want 0 < first <= total", scope, metrics.FirstTokenTime, metrics.TotalTime)
	}
}

// TestProbeSuccessRecordsTiming 覆盖模型监控那一侧: 测活以前完全不进统计, 补上之后必须与转发一样带计时样本,
// 否则只靠监控产生流量的渠道仍然显示"—"。
func TestProbeSuccessRecordsTiming(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-timing.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(conversionTestJSON(conversionTestResponse(llm.APIFormatOpenAIChatCompletion, false)))
	}))
	defer server.Close()

	grantID, channelID := probeTestChannel(t, server.URL)
	if result := ProbeChannelGrant(context.Background(), grantID, false); !result.OK {
		t.Fatalf("probe failed: %+v", result)
	}

	stats := channelStatsOf(t, channelID)
	for scope, metrics := range map[string]model.StatsMetrics{
		"channel":       stats.StatsMetrics,
		"channel model": stats.Models[0].StatsMetrics,
	} {
		if metrics.TimedRequests != 1 || metrics.FirstTokenTime <= 0 || metrics.TotalTime <= 0 {
			t.Fatalf("%s: timed=%d first=%d total=%d, want one timed probe", scope, metrics.TimedRequests, metrics.FirstTokenTime, metrics.TotalTime)
		}
	}
	newest := stats.Health[len(stats.Health)-1]
	if newest.Total != 1 || newest.Success != 1 || newest.AvgFirstTokenMS <= 0 {
		t.Fatalf("health bucket = %+v, want a timed successful probe", newest)
	}
	// 测活带着上游报的 4 个输出 Token: 吞吐必须有值, 健康条的第四行才不是"-"。
	if newest.AvgTokensPerSecond <= 0 {
		t.Fatalf("health throughput = %v, want > 0", newest.AvgTokensPerSecond)
	}
}