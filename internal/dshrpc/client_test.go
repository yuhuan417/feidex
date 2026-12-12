package dshrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestModelRefFormattingAndParsing(t *testing.T) {
	ref := FormatModelRef("pi-ai", "opencode-go/deepseek-v4-pro")
	if ref != "pi-ai::opencode-go/deepseek-v4-pro" {
		t.Fatalf("unexpected ref %q", ref)
	}
	provider, model := ParseModelRef(ref)
	if provider != "pi-ai" || model != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("unexpected parsed provider=%q model=%q", provider, model)
	}
	p2, m2 := ParseModelRef("deepseek-chat")
	if p2 != "" || m2 != "deepseek-chat" {
		t.Fatalf("unexpected fallback parse provider=%q model=%q", p2, m2)
	}
}

func TestClientRPCNotificationsAndEOF(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bridge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
				continue
			}
			switch req.Method {
			case "bridge/initialize":
				_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":` + itoa(req.ID) + `,"result":{"protocolVersion":1,"bridgeVersion":"0.1.0","capabilities":{"steer":true,"goal":true}}}` + "\n"))
				_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","method":"session/event","params":{"sessionId":"s1","seq":0,"time":1,"type":"turn/start","data":{"turn":1}}}` + "\n"))
			case "session/prompt":
				_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":` + itoa(req.ID) + `,"error":{"code":-32010,"message":"no active turn to steer"}}` + "\n"))
			case "bridge/ping":
				// Simulate abrupt server EOF
				return
			}
		}
	}()

	notifCh := make(chan string, 4)
	failCh := make(chan error, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	client, err := Dial(ctx, ClientOptions{
		SocketPath: sock,
		OnNotification: func(method string, _ json.RawMessage) {
			notifCh <- method
		},
		OnTransportFailure: func(err error) {
			failCh <- err
		},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	initRes, err := client.Initialize(ctx)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if initRes.ProtocolVersion != 1 || !initRes.Capabilities.Steer || !initRes.Capabilities.Goal {
		t.Fatalf("unexpected init result: %+v", initRes)
	}

	select {
	case m := <-notifCh:
		if m != "session/event" {
			t.Fatalf("unexpected notification method %q", m)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for notification")
	}

	_, err = client.SessionPrompt(ctx, SessionPromptParams{
		SessionID: "s1",
		Mode:      "steer",
		Content:   []PromptContentPart{{Type: "text", Text: "hi"}},
	})
	if !IsSteerRejected(err) {
		t.Fatalf("expected steer rejected error, got %v", err)
	}

	_, err = client.Ping(ctx)
	if err == nil {
		t.Fatal("expected error after server EOF")
	}

	select {
	case ferr := <-failCh:
		if ferr == nil {
			t.Fatal("expected non-nil transport failure")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for transport failure callback")
	}
	<-serverDone
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestIsBridgeUnavailable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	missing := filepath.Join(t.TempDir(), "missing.sock")
	_, err := Dial(ctx, ClientOptions{SocketPath: missing})
	if err == nil {
		t.Fatal("expected dial to a missing socket to fail")
	}
	if !IsBridgeUnavailable(err) {
		t.Fatalf("missing socket error = %v, want unavailable", err)
	}

	refused := filepath.Join(t.TempDir(), "refused.sock")
	ln, err := net.Listen("unix", refused)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	_ = ln.Close()
	_, err = Dial(ctx, ClientOptions{SocketPath: refused})
	if err == nil {
		t.Fatal("expected dial to a closed listener to fail")
	}
	if !IsBridgeUnavailable(err) {
		t.Fatalf("refused socket error = %v, want unavailable", err)
	}

	if IsBridgeUnavailable(nil) {
		t.Fatal("nil error must not be unavailable")
	}
	if IsBridgeUnavailable(errors.New("dsh bridge client closed")) {
		t.Fatal("unrelated error must not be unavailable")
	}
}
