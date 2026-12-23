package feishu

import (
	"net/http"
	"testing"
	"time"

	"feidex/internal/config"
)

func TestNewAdapterHTTPClientsUseBoundedTimeouts(t *testing.T) {
	a := New(config.FeishuConfig{AppID: "app", AppSecret: "secret"})

	client, ok := a.httpClient.(*http.Client)
	if !ok {
		t.Fatalf("adapter HTTP client = %T, want *http.Client", a.httpClient)
	}
	if client.Timeout != 20*time.Second {
		t.Fatalf("adapter HTTP timeout = %v, want 20s", client.Timeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("adapter HTTP transport = %T, want *http.Transport", client.Transport)
	}
	if transport.ResponseHeaderTimeout != 20*time.Second {
		t.Fatalf("response header timeout = %v, want 20s", transport.ResponseHeaderTimeout)
	}
}
