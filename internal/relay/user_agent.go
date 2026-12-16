package relay

import (
	"net/http"
	"strings"

	"github.com/bestruirui/octopus/internal/model"
)

// withoutDefaultUserAgent enforces an explicit channel UA deletion at the
// transport boundary. The protocol library's BuildHttpRequest unconditionally
// supplies axonhub/1.0 when Header.Get is empty, even for an explicit empty entry.
// Copy the client only for channels requesting this operation; shared clients
// and account transport generations must not be mutated.
func withoutDefaultUserAgent(client *http.Client, headers []model.CustomHeader) *http.Client {
	if client == nil {
		return nil
	}
	for i := len(headers) - 1; i >= 0; i-- {
		h := headers[i]
		if !strings.EqualFold(strings.TrimSpace(h.HeaderKey), "User-Agent") || (h.Op != model.CustomHeaderOpDelete && h.HeaderValue == "") {
			continue
		}
		if h.Op != model.CustomHeaderOpDelete {
			return client
		}
		copyClient := *client
		base := client.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		copyClient.Transport = omitUserAgentTransport{base}
		return &copyClient
	}
	return client
}

type omitUserAgentTransport struct{ base http.RoundTripper }

func (t omitUserAgentTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	copyRequest := request.Clone(request.Context())
	copyRequest.Header["User-Agent"] = nil // Suppress Go's own default too.
	return t.base.RoundTrip(copyRequest)
}

func (t omitUserAgentTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
