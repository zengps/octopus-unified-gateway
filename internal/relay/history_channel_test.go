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

// An unfiltered channel must see the original signed history after failover.
func TestOMPHistoryOffDoesNotStripOnUpstreamRejection(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "history.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	resetRoutes()
	t.Cleanup(resetRoutes)
	t.Cleanup(Clear)
	var got []string
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"message":"encrypted_content belongs to another account"}}`))
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(conversionTestJSON(conversionTestResponse(llm.APIFormatOpenAIResponse, false)))
	}))
	defer second.Close()
	ctx := context.Background()
	items := []model.GroupItemInput{}
	for n, base := range []string{first.URL, second.URL} {
		ch, err := op.ChannelCreate(&model.ChannelDetail{ChannelConfig: model.ChannelConfig{Name: []string{"history-first", "history-second"}[n], Enabled: true, BaseURL: base}, Keys: []model.ChannelKeyConfig{{Name: "local", Key: "local-only", Enabled: true}}, Models: []string{"model"}, Grants: []model.ChannelGrantConfig{{ModelName: "model", KeyName: "local", Protocols: model.ProtocolOpenAIResponse}}}, ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer op.ChannelDel(ch.ID, ctx)
		for _, g := range op.ChannelGrantCandidates() {
			if g.ChannelID == ch.ID {
				items = append(items, model.GroupItemInput{ChannelGrantID: g.ID})
			}
		}
	}
	cfg := model.DefaultGroupRelayConfig()
	cfg.MemberMaxAttempts = 1
	cfg.HoldOnTotalFailure = false
	group, err := op.GroupCreate(&model.GroupCreateRequest{Name: "history-off", Mode: model.GroupModeFailover, RelayConfig: cfg, Items: items}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer op.GroupDel(group.ID, ctx)
	defer ResetRouteState(group.ID)
	body := `{"model":"history-off","input":[{"type":"reasoning","id":"rs_old","encrypted_content":"keep-original"},{"role":"user","content":"continue"}],"stream":false}`
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req.WithContext(requestCtx)
	c.Set("client_profile", "omp")
	Forward(llm.APIFormatOpenAIResponse)(c)
	if rec.Code != 200 {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body.String())
	}
	if len(got) == 0 || !strings.Contains(got[len(got)-1], "keep-original") {
		t.Fatalf("off channel lost original history; attempts=%d bodies=%q", len(got), got)
	}
	if len(got) != 2 {
		t.Fatalf("attempts=%d want 2", len(got))
	}
}

func TestOMPChannelHistoryRouting(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "per-channel.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	resetRoutes()
	t.Cleanup(resetRoutes)
	t.Cleanup(Clear)
	const history = `{"type":"reasoning","id":"rs_old","encrypted_content":"opaque-old","summary":[{"type":"summary_text","text":"retain-plan"}]},{"type":"function_call","id":"fc_old","call_id":"call_keep","name":"lookup","arguments":"{\"id\":9007199254740993}"},{"type":"function_call_output","call_id":"call_keep","output":"retained-result"},{"role":"user","content":"continue"}`
	for _, tc := range []struct {
		name, profile, input         string
		firstOn, secondOn, failFirst bool
		calls, status                int
		manual                       bool
	}{
		{"on_to_off", "omp", history, true, false, true, 2, 200, false},
		{"off_to_on", "omp", history, false, true, true, 2, 200, false},
		{"non_omp_untouched", "", history, true, false, false, 1, 200, false},
		{"compaction_on_to_off", "omp", `{"type":"compaction_summary","encrypted_content":"compact-old"},{"role":"user","content":"continue"}`, false, true, false, 1, 200, false},
		{"all_on_refuses_compaction", "omp", `{"type":"compaction","encrypted_content":"compact-old"}`, true, true, false, 0, 400, false},
		{"manual_refuses_without_holding", "omp", `{"type":"compaction","encrypted_content":"compact-old"}`, true, false, false, 0, 400, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type seenAttempt struct {
				channel int
				body    string
			}
			var got []seenAttempt
			servers := make([]*httptest.Server, 2)
			items := make([]model.GroupItemInput, 0, 2)
			ctx := context.Background()
			for idx, on := range []bool{tc.firstOn, tc.secondOn} {
				n := idx
				servers[n] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					got = append(got, seenAttempt{n, string(b)})
					w.Header().Set("Content-Type", "application/json")
					if tc.failFirst && len(got) == 1 {
						w.WriteHeader(503)
						_, _ = w.Write([]byte(`{"error":{"message":"temporary failure"}}`))
						return
					}
					_, _ = w.Write(conversionTestJSON(conversionTestResponse(llm.APIFormatOpenAIResponse, false)))
				}))
				defer servers[n].Close()
				ch, err := op.ChannelCreate(&model.ChannelDetail{ChannelConfig: model.ChannelConfig{Name: tc.name + []string{"-a", "-b"}[n], BaseURL: servers[n].URL, Enabled: true, OMPHistoryCompatibility: on}, Keys: []model.ChannelKeyConfig{{Name: "local", Key: "local-only", Enabled: true}}, Models: []string{"model"}, Grants: []model.ChannelGrantConfig{{ModelName: "model", KeyName: "local", Protocols: model.ProtocolOpenAIResponse}}}, ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer op.ChannelDel(ch.ID, ctx)
				for _, g := range op.ChannelGrantCandidates() {
					if g.ChannelID == ch.ID {
						items = append(items, model.GroupItemInput{ChannelGrantID: g.ID})
					}
				}
			}
			cfg := model.DefaultGroupRelayConfig()
			cfg.MemberMaxAttempts = 1
			cfg.HoldOnTotalFailure = true
			group, err := op.GroupCreate(&model.GroupCreateRequest{Name: tc.name, Mode: model.GroupModeFailover, RelayConfig: cfg, Items: items}, ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer op.GroupDel(group.ID, ctx)
			defer ResetRouteState(group.ID)
			if tc.manual {
				mode := model.GroupModeManual
				active := group.Items[0].ID
				group, err = op.GroupUpdate(group.ID, &model.GroupUpdateRequest{Mode: &mode, ActiveItemID: &active}, ctx)
				if err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"`+tc.name+`","input":[`+tc.input+`],"stream":false}`))
			req.Header.Set("Content-Type", "application/json")
			reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = req.WithContext(reqCtx)
			c.Set("client_profile", tc.profile)
			Forward(llm.APIFormatOpenAIResponse)(c)
			if rec.Code != tc.status || len(got) != tc.calls {
				t.Fatalf("HTTP=%d want=%d calls=%d want=%d response=%s", rec.Code, tc.status, len(got), tc.calls, rec.Body.String())
			}
			for _, attempt := range got {
				on := []bool{tc.firstOn, tc.secondOn}[attempt.channel] && tc.profile == "omp"
				if strings.Contains(tc.input, "opaque-old") {
					if strings.Contains(attempt.body, "opaque-old") == on {
						t.Fatalf("channel %d on=%t incorrect history: %s", attempt.channel, on, attempt.body)
					}
					for _, keep := range []string{"retain-plan", "call_keep", "retained-result", "9007199254740993"} {
						if !strings.Contains(attempt.body, keep) {
							t.Fatalf("lost %s: %s", keep, attempt.body)
						}
					}
				} else if !strings.Contains(attempt.body, "compact-old") {
					t.Fatalf("unfiltered channel lost compacted history: %s", attempt.body)
				}
			}
			if tc.status == 400 {
				for _, i := range group.Items {
					gr, _ := op.ChannelGrantGet(i.ChannelGrantID)
					ch, _ := op.ChannelGet(gr.ChannelModel.ChannelID)
					if ch.RequestFailed != 0 {
						t.Fatal("local history rejection penalized upstream")
					}
				}
			}
		})
	}
}
