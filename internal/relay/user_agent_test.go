package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestUserAgentDeletionSurvivesProtocolRequestBuilder(t *testing.T) {
	seen := make(chan bool, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, present := r.Header["User-Agent"]
		seen <- present
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	channel := model.Channel{ChannelConfig: model.ChannelConfig{CustomHeader: []model.CustomHeader{
		{Op: model.CustomHeaderOpDelete, HeaderKey: "User-Agent"},
	}}}
	client, closeIdle, err := resolveUpstreamClient(channel, model.ChannelKey{})
	if err != nil {
		t.Fatal(err)
	}
	if closeIdle != nil {
		defer closeIdle()
	}
	r, err := httpclient.BuildHttpRequest(context.Background(), &httpclient.Request{
		Method: http.MethodGet, URL: upstream.URL, Headers: http.Header{"User-Agent": nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if <-seen {
		t.Fatal("wire request contains a UA after explicit channel deletion")
	}
}
