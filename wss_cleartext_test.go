package thalovant

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The hub access key rides in the WebSocket URL's query. Over ws:// anyone on
// the path reads it, so a ws:// endpoint is refused unless its host is
// loopback or the caller set AllowCleartext.

const cleartextRefusal = ": the access key would travel unencrypted; use wss://, or set AllowCleartext if you trust this network"

func TestCleartextWebSocketIsRefusedOffLoopback(t *testing.T) {
	authorization := "synthetic-authorization-" + NewRequestID()
	for endpoint, host := range map[string]string{
		"ws://hub.example/ws":                       "hub.example",
		"WS://Hub.Example:5678":                     "Hub.Example",
		"ws://192.0.2.10:5678":                      "192.0.2.10",
		"ws://[2001:db8::1]:5678":                   "2001:db8::1",
		"ws://128.0.0.1":                            "128.0.0.1",
		"ws://localhost.example":                    "localhost.example",
		"ws://127.0.0.1.example":                    "127.0.0.1.example",
		"ws://0.0.0.0:5678":                         "0.0.0.0",
		"ws://:5678":                                "an endpoint with no host",
		"ws://person:endpoint-password@hub.example": "hub.example",
		"ws://hub.example/ws?ticket=endpoint-query": "hub.example",
	} {
		got, err := authorizedWSSURL(endpoint, authorization, false)
		if got != "" || !errors.Is(err, ErrConnection) {
			t.Fatalf("%s: got %q, %v; want a refusal", endpoint, got, err)
		}
		want := ErrConnection.Error() + ": refusing ws:// to " + host + cleartextRefusal
		if err.Error() != want {
			t.Fatalf("%s: refusal reads %q, want %q", endpoint, err, want)
		}
		for _, private := range []string{authorization, "authorization", "endpoint-password", "endpoint-query", "?"} {
			if strings.Contains(err.Error(), private) {
				t.Fatalf("%s: the refusal carries %q", endpoint, private)
			}
		}
	}
}

func TestCleartextWebSocketIsKeptOnLoopback(t *testing.T) {
	for _, endpoint := range []string{
		"ws://localhost:5678",
		"ws://LOCALHOST/ws",
		"ws://127.0.0.1:5678",
		"ws://127.8.9.10",
		"ws://127.255.255.254:1",
		"ws://[::1]:5678",
	} {
		assertAuthorizedWSSURL(t, endpoint, false)
	}
}

func TestEncryptedWebSocketIsNeverRefused(t *testing.T) {
	for _, allow := range []bool{false, true} {
		assertAuthorizedWSSURL(t, "wss://hub.example/ws", allow)
		assertAuthorizedWSSURL(t, "wss://192.0.2.10:5678", allow)
	}
}

func TestAllowCleartextLetsARemoteCleartextEndpointThrough(t *testing.T) {
	assertAuthorizedWSSURL(t, "ws://hub.example/ws", true)
	assertAuthorizedWSSURL(t, "ws://192.0.2.10:5678", true)
}

// assertAuthorizedWSSURL checks the endpoint comes back as it was, with the
// authorization added to its query.
func assertAuthorizedWSSURL(t *testing.T, endpoint string, allowCleartext bool) {
	t.Helper()
	got, err := authorizedWSSURL(endpoint, "synthetic-authorization", allowCleartext)
	if err != nil {
		t.Fatalf("%s (AllowCleartext %v): %v", endpoint, allowCleartext, err)
	}
	before, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	after, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if after.Scheme != before.Scheme || after.Host != before.Host || after.Path != before.Path {
		t.Fatalf("%s became %s://%s%s", endpoint, after.Scheme, after.Host, after.Path)
	}
	if after.Query().Get("authorization") != "synthetic-authorization" {
		t.Fatalf("%s: the authorization is missing from the query", endpoint)
	}
}

func TestLoopbackHostsAreLiteral(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":        true,
		"LocalHost":        true,
		"127.0.0.1":        true,
		"127.1.2.3":        true,
		"::1":              true,
		"":                 false,
		"localhost.":       false,
		"localhost.local":  false,
		"126.255.255.255":  false,
		"128.0.0.1":        false,
		"127.1":            false,
		"2130706433":       false,
		"::2":              false,
		"::":               false,
		"hub.example":      false,
		"127.0.0.1.nip.io": false,
	} {
		if got := isLoopbackHost(host); got != want {
			t.Fatalf("isLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// cleartextTransport is a transport for a ws:// endpoint whose dials are
// counted and never leave the process.
func cleartextTransport(endpoint string) (*WSSTransport, *atomic.Int32, string) {
	accessKey := "synthetic-access-" + NewRequestID()
	transport := NewWSSTransport(Identity{
		AccessKey:          accessKey,
		Password:           "synthetic-password",
		SiteID:             "synthetic-site",
		DataPlaneEndpoints: HubDataPlaneEndpoints{WSS: endpoint},
	})
	dials := &atomic.Int32{}
	transport.dial = func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("synthetic dial refused")
	}
	return transport, dials, accessKey
}

func TestConnectRefusesCleartextBeforeDialing(t *testing.T) {
	transport, dials, accessKey := cleartextTransport("ws://hub.example:5678/ws")
	if transport.AllowCleartext {
		t.Fatal("AllowCleartext must default to false")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := transport.Connect(ctx)
	if !errors.Is(err, ErrConnection) || !strings.Contains(err.Error(), "refusing ws:// to hub.example"+cleartextRefusal) {
		t.Fatalf("Connect = %v, want the cleartext refusal", err)
	}
	if dials.Load() != 0 {
		t.Fatalf("a refused endpoint was dialed %d times", dials.Load())
	}
	health := transport.Healthcheck()
	if health.Connected || !strings.Contains(health.LastError, "refusing ws:// to hub.example") {
		t.Fatalf("health after a refusal: %+v", health)
	}
	for _, text := range []string{err.Error(), health.LastError} {
		if strings.Contains(text, accessKey) || strings.Contains(text, transport.Authorization()) || strings.Contains(text, "authorization") {
			t.Fatalf("the refusal carries the credential: %s", text)
		}
	}
}

func TestConnectDialsCleartextWhenAllowed(t *testing.T) {
	transport, dials, _ := cleartextTransport("ws://hub.example:5678/ws")
	transport.AllowCleartext = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := transport.Connect(ctx)
	if !errors.Is(err, ErrConnection) || strings.Contains(err.Error(), "refusing ws://") {
		t.Fatalf("Connect = %v, want the dial's own failure", err)
	}
	if dials.Load() == 0 {
		t.Fatal("an allowed cleartext endpoint was never dialed")
	}
}

func TestConnectDialsCleartextOnLoopbackWithoutTheOption(t *testing.T) {
	transport, dials, _ := cleartextTransport("ws://127.0.0.1:5678/ws")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := transport.Connect(ctx)
	if !errors.Is(err, ErrConnection) || strings.Contains(err.Error(), "refusing ws://") {
		t.Fatalf("Connect = %v, want the dial's own failure", err)
	}
	if dials.Load() == 0 {
		t.Fatal("a loopback cleartext endpoint was never dialed")
	}
}

func TestClientOptionsCarryAllowCleartext(t *testing.T) {
	identity := Identity{
		AccessKey:          "synthetic-access",
		Password:           "synthetic-password",
		SiteID:             "synthetic-site",
		DataPlaneEndpoints: HubDataPlaneEndpoints{WSS: "ws://hub.example:5678/ws"},
	}
	for _, allow := range []bool{false, true} {
		client, err := NewClientWithOptions(identity, ClientOptions{Protocol: ProtocolWSS, AllowCleartext: allow})
		if err != nil {
			t.Fatal(err)
		}
		transport, ok := client.Transport.(*WSSTransport)
		if !ok {
			t.Fatalf("transport is %T, want *WSSTransport", client.Transport)
		}
		if transport.AllowCleartext != allow {
			t.Fatalf("AllowCleartext = %v, want %v", transport.AllowCleartext, allow)
		}
	}
}
