package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

func holdTestIntervals(t *testing.T, minDelay, maxDelay time.Duration) {
	t.Helper()
	oldMin, oldMax := holdBackoffMin, holdBackoffMax
	holdBackoffMin, holdBackoffMax = minDelay, maxDelay
	t.Cleanup(func() { holdBackoffMin, holdBackoffMax = oldMin, oldMax })
}

func holdTestForward(t *testing.T, groupName string, streaming bool, ctx context.Context) (*httptest.ResponseRecorder, <-chan struct{}) {
	t.Helper()
	body := conversionTestRequest(llm.APIFormatAnthropicMessage, streaming, false)
	body["model"] = groupName
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(conversionTestJSON(body)))).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() {
		Forward(llm.APIFormatAnthropicMessage)(c)
		close(done)
	}()
	return recorder, done
}

func holdTestWait(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("held request did not finish")
	}
}

func holdTestWaiting(t *testing.T, groupName string) RequestState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var state RequestState
		for _, request := range requests {
			if request.Model == groupName && request.ID > state.ID {
				state = *request
			}
		}
		mu.Unlock()
		if state.Status == StatusRunning && !state.Sending && strings.Contains(state.Error, "waiting for upstream recovery") {
			return state
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("request did not enter a logged hold round")
	return RequestState{}
}

// Short backoff intervals exercise multiple down rounds, while the actual member
// cooldown remains one second. The fake verifies that no send bypasses cooldown.
func TestForwardHoldOnTotalFailureRecoversWithoutError(t *testing.T) {
	relayTestDB(t)
	holdTestIntervals(t, 100*time.Millisecond, 200*time.Millisecond)
	for _, streaming := range []bool{true, false} {
		name := "hold-recovery-nonstream"
		if streaming {
			name = "hold-recovery-stream"
		}
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			var sendMu sync.Mutex
			var sendTimes []time.Time
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sendMu.Lock()
				sendTimes = append(sendTimes, time.Now())
				sendMu.Unlock()
				if hits.Add(1) <= 3 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"local fake is down"}}`))
					return
				}
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(conversionTestStream(llm.APIFormatAnthropicMessage, false, true)))
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(conversionTestJSON(conversionTestResponse(llm.APIFormatAnthropicMessage, false)))
				}
			}))
			t.Cleanup(server.Close)
			channelID, grant := relayTestMember(t, name, server.URL, model.ProtocolAnthropicMessage)
			config := model.DefaultGroupRelayConfig()
			config.MemberMaxAttempts = 1
			config.MemberCooldownSeconds = 1
			group := relayTestGroup(t, name, config, grant)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			recorder, done := holdTestForward(t, group.Name, streaming, ctx)
			holdTestWait(t, done)

			if hits.Load() != 4 || recorder.Code != http.StatusOK {
				t.Fatalf("sends=%d status=%d body=%s", hits.Load(), recorder.Code, recorder.Body.String())
			}
			body := recorder.Body.String()
			if !strings.Contains(body, "Hello") || strings.Contains(body, "local fake is down") || strings.Contains(body, `"type":"error"`) {
				t.Fatalf("expected only a clean recovered response: %s", body)
			}
			if streaming {
				if !strings.HasPrefix(body, ": keepalive\n\n") || strings.Count(body, "message_start") != 2 {
					// Each message_start appears once as the event name and once in data.
					t.Fatalf("keepalives must precede exactly one real message: %s", body)
				}
			} else if strings.Contains(body, "keepalive") || !strings.HasPrefix(body, "{") {
				t.Fatalf("non-stream hold wrote bytes before the complete JSON: %s", body)
			}
			sendMu.Lock()
			for i := 1; i < len(sendTimes); i++ {
				if elapsed := sendTimes[i].Sub(sendTimes[i-1]); elapsed < time.Second {
					t.Errorf("member cooldown bypassed: sends %d and %d separated by %s", i, i+1, elapsed)
				}
			}
			sendMu.Unlock()
			state := relayTestState(t, group.Name)
			if state.Status != StatusSuccess || state.Error != "" {
				t.Fatalf("state=%s error=%s", state.Status, state.Error)
			}
			waiting := 0
			for _, retry := range state.RetryErrors {
				if strings.Contains(retry.Error, "waiting for upstream recovery; retrying round") {
					waiting++
					if retry.TargetChannelKey != "" || retry.TargetModel != "" {
						t.Errorf("hold retained the previous send's target: %+v", retry)
					}
				}
			}
			if waiting < 3 {
				t.Fatalf("down rounds missing from request log: %+v", state.RetryErrors)
			}
			stats, err := op.ChannelGet(channelID)
			if err != nil || stats.RequestFailed != 3 || stats.RequestSuccess != 1 {
				t.Fatalf("stats=%+v err=%v", stats, err)
			}
		})
	}
}

func TestForwardHoldOnTotalFailureCancelReleases(t *testing.T) {
	relayTestDB(t)
	holdTestIntervals(t, time.Hour, time.Hour)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	channelID, grant := relayTestMember(t, "hold-cancel", server.URL, model.ProtocolAnthropicMessage)
	config := model.DefaultGroupRelayConfig()
	config.MemberMaxAttempts = 1
	group := relayTestGroup(t, "hold-cancel", config, grant)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recorder, done := holdTestForward(t, group.Name, true, ctx)
	state := holdTestWaiting(t, group.Name)
	started := time.Now()
	// This is the owner cancellation path used by omp's request controls.
	CancelRequest(state.ID)
	holdTestWait(t, done)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("cancel took %s", elapsed)
	}
	if state = relayTestState(t, group.Name); state.Status != StatusCanceled || state.Sending {
		t.Fatalf("held cancel did not finish: %+v", state)
	}
	if hits.Load() != 1 || strings.Contains(recorder.Body.String(), "error") {
		t.Fatalf("cancel retried or emitted an error: sends=%d body=%s", hits.Load(), recorder.Body.String())
	}
	waitFor(t, "held cancellation to release in-flight counters", func() bool {
		stats := channelStatsOf(t, channelID)
		return stats.InFlight == 0 && len(stats.Keys) == 1 && stats.Keys[0].InFlight == 0
	})
}

func TestForwardHoldOnTotalFailureBoundedSendsPerRound(t *testing.T) {
	relayTestDB(t)
	holdTestIntervals(t, 100*time.Millisecond, 200*time.Millisecond)
	var hits atomic.Int32
	var roundsMu sync.Mutex
	var sendsPerRound []int
	sends := 0
	name := "hold-bounded"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		roundsMu.Lock()
		sends++
		roundsMu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	_, grant := relayTestMember(t, name, server.URL, model.ProtocolAnthropicMessage)
	config := model.DefaultGroupRelayConfig()
	config.MemberMaxAttempts = 2
	config.MemberRetryIntervalSeconds = 1
	config.MemberCooldownSeconds = 1
	group := relayTestGroup(t, name, config, grant)
	_, updates := OpenRequestStream()
	defer CloseRequestStream(updates)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recorder, done := holdTestForward(t, name, false, ctx)
	deadline := time.NewTimer(12 * time.Second)
	defer deadline.Stop()
	for hits.Load() < 4 {
		select {
		case state := <-updates:
			if state.Model != name || state.Sending || !strings.Contains(state.Error, "waiting for upstream recovery") {
				continue
			}
			roundsMu.Lock()
			sendsPerRound = append(sendsPerRound, sends)
			sends = 0
			roundsMu.Unlock()
		case <-deadline.C:
			t.Fatalf("did not observe multiple bounded rounds: sends=%d rounds=%v", hits.Load(), sendsPerRound)
		}
	}
	cancel()
	holdTestWait(t, done)
	for i, count := range sendsPerRound {
		if count > 2 {
			t.Errorf("round %d sent %d requests, exceeded per-member budget 2", i+1, count)
		}
	}
	if len(sendsPerRound) == 0 || sendsPerRound[0] != 2 || hits.Load() != 4 || recorder.Body.Len() != 0 || relayTestState(t, group.Name).Status != StatusCanceled {
		t.Fatalf("total sends=%d rounds=%v body=%s state=%s", hits.Load(), sendsPerRound, recorder.Body.String(), relayTestState(t, group.Name).Status)
	}
}

func TestForwardHoldOptionOffRejects(t *testing.T) {
	relayTestDB(t)
	config := model.DefaultGroupRelayConfig()
	config.HoldOnTotalFailure = false
	config.MemberMaxAttempts = 1
	config.MemberRetryIntervalSeconds = 1
	for _, blocked := range []bool{false, true} {
		name := "hold-off-budget"
		var grants []int
		want := http.StatusBadGateway
		if blocked {
			name, want = "hold-off-blocked", http.StatusServiceUnavailable
		} else {
			var hits atomic.Int32
			server := relayTestServer(t, &hits, "text/event-stream", emptyReplyWire(llm.APIFormatAnthropicMessage, true))
			_, grant := relayTestMember(t, name, server.URL, model.ProtocolAnthropicMessage)
			grants = append(grants, grant)
		}
		group := relayTestGroup(t, name, config, grants...)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recorder, done := holdTestForward(t, group.Name, true, ctx)
		holdTestWait(t, done)
		cancel()
		if recorder.Code != want || strings.Contains(recorder.Body.String(), "keepalive") || relayTestState(t, name).Status != StatusFailed {
			t.Fatalf("option off: status=%d want=%d body=%s", recorder.Code, want, recorder.Body.String())
		}
	}
}

func TestHoldBackoffBounds(t *testing.T) {
	for round := range 20 {
		for range 20 {
			delay := holdBackoff(round)
			base := min(5*time.Second*time.Duration(1<<max(0, round-1)), time.Minute)
			if delay < base || delay > min(base+base/4, time.Minute) {
				t.Fatalf("round %d delay %s out of bounds for base %s", round, delay, base)
			}
		}
	}
}

func TestRequestWaitForKeepaliveAndClientCancel(t *testing.T) {
	Clear()
	t.Cleanup(Clear)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := newRequestState(ctx, "wait-for", "", 0, model.ProtocolAnthropicMessage, "{}", 0, RequestSourceRelay)
	beats := make(chan struct{}, 1)
	done := make(chan bool, 1)
	go func() {
		done <- request.waitFor(request.requestCtx, time.Hour, time.Millisecond, func() {
			select {
			case beats <- struct{}{}:
			default:
			}
		})
	}()
	select {
	case <-beats:
	case <-time.After(time.Second):
		t.Fatal("no periodic keepalive")
	}
	cancel()
	select {
	case waited := <-done:
		if waited || relayTestState(t, "wait-for").Status != StatusCanceled {
			t.Fatal("client cancellation did not interrupt wait")
		}
	case <-time.After(time.Second):
		t.Fatal("client cancellation blocked")
	}
}
