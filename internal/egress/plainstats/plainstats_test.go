package plainstats

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// TestTraceAggregatesPerChannel 守聚合口径: 每条请求的 GotConn 落到它自己的渠道,
// 新连接与复用连接分开计, 协商协议去重后排序, 没有流量的渠道不出现。
func TestTraceAggregatesPerChannel(t *testing.T) {
	reset()
	t.Cleanup(reset)

	current.record(2, false, "h2", false)
	current.record(2, true, "h2", false)
	current.record(2, false, "http/1.1", true)
	current.record(1, true, "h2", false)

	got := Snapshot()
	want := []ChannelTLS{
		{ChannelID: 1, Reused: 1, Protocols: []string{"h2"}},
		{ChannelID: 2, New: 2, Reused: 1, Resumed: 1, Protocols: []string{"h2", "http/1.1"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
}

// TestTraceCountsKeepAlive 用真实 TLS 服务器守"新连接 / 复用"两个计数: 同一客户端连发
// 三次, 只有第一次拨号, 后两次必须记成复用。
func TestTraceCountsKeepAlive(t *testing.T) {
	reset()
	t.Cleanup(reset)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	client := server.Client()

	for range 3 {
		request, err := http.NewRequestWithContext(Trace(context.Background(), 9), http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}

	got := Snapshot()
	if len(got) != 1 {
		t.Fatalf("snapshot = %+v, want one channel", got)
	}
	entry := got[0]
	if entry.ChannelID != 9 || entry.New != 1 || entry.Reused != 2 {
		t.Fatalf("channel counters = %+v, want id 9 new 1 reused 2", entry)
	}
	if !reflect.DeepEqual(entry.Protocols, []string{"http/1.1"}) {
		t.Fatalf("protocols = %v, want [http/1.1]", entry.Protocols)
	}
}

// TestTraceCountsEveryRequestConcurrently: 并发请求可以落在多条连接上, 但每条请求都
// 必须恰好记一次, 既不能漏记也不能重复。
func TestTraceCountsEveryRequestConcurrently(t *testing.T) {
	reset()
	t.Cleanup(reset)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	client := server.Client()
	transport := client.Transport.(*http.Transport)
	transport.MaxIdleConnsPerHost = 4

	const requests = 16
	done := make(chan error, requests)
	for range requests {
		go func() {
			request, err := http.NewRequestWithContext(Trace(context.Background(), 4), http.MethodGet, server.URL, nil)
			if err != nil {
				done <- err
				return
			}
			response, err := client.Do(request)
			if err != nil {
				done <- err
				return
			}
			_, _ = io.Copy(io.Discard, response.Body)
			done <- response.Body.Close()
		}()
	}
	for range requests {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	got := Snapshot()
	if len(got) != 1 {
		t.Fatalf("snapshot = %+v, want one channel", got)
	}
	if total := got[0].New + got[0].Reused; total != requests {
		t.Fatalf("counted %d requests (new %d, reused %d), want %d", total, got[0].New, got[0].Reused, requests)
	}
	if got[0].New < 1 {
		t.Fatalf("new connections = %d, want at least one dial", got[0].New)
	}
}

// TestTraceWithoutChannelIsIgnored: 没有渠道 ID 的路径不参与统计, 免得页面出现一条
// 不属于任何渠道的行。
func TestTraceWithoutChannelIsIgnored(t *testing.T) {
	reset()
	t.Cleanup(reset)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	ctx := Trace(context.Background(), 0)
	if ctx != context.Background() {
		t.Fatal("Trace(0) replaced the context")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()

	if got := Snapshot(); len(got) != 0 {
		t.Fatalf("snapshot = %+v, want empty", got)
	}
}

// TestMeasureCapturesGoDefaultHello 守启动自捕: 探针只连 127.0.0.1, 抓到的必须是
// 能算出 JA3 与 JA4 的真 ClientHello, 且 offering 了明文渠道实际发送的两个 ALPN。
func TestMeasureCapturesGoDefaultHello(t *testing.T) {
	reset()
	t.Cleanup(reset)

	Measure("")
	capture := GoCapture()
	if !capture.Done {
		t.Fatal("Go hello capture did not finish")
	}
	if capture.Err != "" {
		t.Fatalf("Go hello capture failed: %s", capture.Err)
	}
	if len(capture.JA3) != 32 {
		t.Fatalf("JA3 = %q, want a 32-character MD5", capture.JA3)
	}
	if parts := strings.Split(capture.JA4, "_"); len(parts) != 3 || parts[0] == "" {
		t.Fatalf("JA4 = %q, want a three-part fingerprint", capture.JA4)
	}
	if !reflect.DeepEqual(capture.ALPN, defaultALPN) {
		t.Fatalf("offered ALPN = %v, want %v", capture.ALPN, defaultALPN)
	}
	if !strings.HasPrefix(capture.JA3String, "771,") && !strings.HasPrefix(capture.JA3String, "772,") {
		t.Fatalf("JA3 string starts with %q, want the TLS 1.2/1.3 legacy version", capture.JA3String[:4])
	}

	// 再调一次不能重新测, 页面依赖它一次启动只测一次。
	Measure("")
	if again := GoCapture(); again.JA3 != capture.JA3 || again.JA4 != capture.JA4 {
		t.Fatalf("second Measure changed the capture: %+v vs %+v", again, capture)
	}
}

// TestMeasureWithoutHelperKeepsTemplate: 没有 SChannel helper 时自捕必须结束为失败,
// 页面据此保留 profile template, 而不是显示未测量的指纹。
func TestMeasureWithoutHelperKeepsTemplate(t *testing.T) {
	reset()
	t.Cleanup(reset)

	Measure("")
	deadline := make(chan struct{})
	go func() {
		for !HelperCapture().Done {
		}
		close(deadline)
	}()
	<-deadline
	if capture := HelperCapture(); capture.JA3 != "" {
		t.Fatalf("helper capture without a helper produced JA3 %q", capture.JA3)
	}
}