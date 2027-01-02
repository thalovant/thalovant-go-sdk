package thalovant

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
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
		"ws://[::ffff:127.0.0.1]:5678":              "::ffff:127.0.0.1",
		"ws://128.0.0.1":                            "128.0.0.1",
		"ws://localhost.example":                    "localhost.example",
		"ws://127.0.0.1.example":                    "127.0.0.1.example",
		"ws://0.0.0.0:5678":                         "0.0.0.0",
		"ws://:5678":                                "an endpoint with no host",
		"ws://person:endpoint-password@hub.example": "hub.example",
		"ws://hub.example/ws?ticket=endpoint-query": "hub.example",
	} {
		got, err := authorizedWSSURL(endpoint, authorization, false)
		if got != "" || !errors.Is(err, ErrCleartextRefused) || !errors.Is(err, ErrConnection) {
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

func TestAnotherBadEndpointIsNotACleartextRefusal(t *testing.T) {
	_, err := authorizedWSSURL("https://hub.example/ws", "synthetic-authorization", false)
	if !errors.Is(err, ErrConnection) || errors.Is(err, ErrCleartextRefused) {
		t.Fatalf("got %v, want a plain connection error", err)
	}
	if errors.Is(ErrConnection, ErrCleartextRefused) {
		t.Fatal("every connection error reads as a cleartext refusal")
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
		"127.255.255.255":  true,
		"::1":              true,
		"0:0:0:0:0:0:0:1":  true,
		"":                 false,
		"localhost.":       false,
		"localhost.local":  false,
		"126.255.255.255":  false,
		"128.0.0.1":        false,
		"127.1":            false,
		"2130706433":       false,
		"::ffff:127.0.0.1": false,
		"::FFFF:127.0.0.1": false,
		"::ffff:7f00:1":    false,
		"::127.0.0.1":      false,
		"::1%lo":           false,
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
	if !errors.Is(err, ErrCleartextRefused) || !strings.Contains(err.Error(), "refusing ws:// to hub.example"+cleartextRefusal) {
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

// cleartextSession is a session whose every attempt is a client on transport,
// and the count of those attempts.
func cleartextSession(t *testing.T, transport *WSSTransport, policy HubSessionPolicy) (*HubSession, *atomic.Int32) {
	t.Helper()
	attempts := &atomic.Int32{}
	session, err := NewHubSession(func(ctx context.Context) (HubSessionClient, error) {
		attempts.Add(1)
		client := &Client{Identity: transport.Identity, Transport: transport, ConnectTimeout: 5 * time.Second}
		if err := client.Connect(ctx); err != nil {
			_ = client.Close(context.Background())
			return nil, err
		}
		return client, nil
	}, policy, WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	return session, attempts
}

func TestRunReturnsACleartextRefusalAtOnce(t *testing.T) {
	transport, dials, accessKey := cleartextTransport("ws://hub.example:5678/ws")
	session, attempts := cleartextSession(t, transport, quickPolicy())
	defer session.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := session.Run(ctx)
	if !errors.Is(err, ErrCleartextRefused) || !errors.Is(err, ErrConnection) {
		t.Fatalf("Run = %v, want the cleartext refusal", err)
	}
	if !strings.Contains(err.Error(), "refusing ws:// to hub.example"+cleartextRefusal) || strings.Contains(err.Error(), accessKey) {
		t.Fatalf("Run's error reads %q", err)
	}
	if attempts.Load() != 1 || dials.Load() != 0 {
		t.Fatalf("%d attempts and %d dials, want one attempt and no dial", attempts.Load(), dials.Load())
	}
}

func TestRunStillRetriesAnAllowedCleartextLinkThatFails(t *testing.T) {
	transport, dials, _ := cleartextTransport("ws://hub.example:5678/ws")
	transport.AllowCleartext = true
	session, _ := cleartextSession(t, transport, quickPolicy())
	ran := make(chan error, 1)
	go func() { ran <- session.Run(context.Background()) }()
	waitFor(t, func() bool { return dials.Load() >= 3 })
	if err := session.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("Run on a closed session = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Close")
	}
}

// Both had a link before, which is when a question waits for one.
func TestAQuestionDoesNotWaitOnACleartextRefusal(t *testing.T) {
	t.Run("client", func(t *testing.T) {
		transport, dials, _ := cleartextTransport("ws://hub.example:5678/ws")
		client := &Client{Identity: transport.Identity, Transport: transport, ConnectTimeout: 5 * time.Second}
		client.proveLink()
		began := time.Now()
		_, err := client.AskWithOptions(context.Background(), "turn on the lamp", quickAsk)
		if !errors.Is(err, ErrCleartextRefused) || time.Since(began) > 2*time.Second {
			t.Fatalf("took %v (%v), want the refusal at once", time.Since(began), err)
		}
		if dials.Load() != 0 {
			t.Fatalf("a refused endpoint was dialed %d times", dials.Load())
		}
	})
	t.Run("session", func(t *testing.T) {
		transport, dials, _ := cleartextTransport("ws://hub.example:5678/ws")
		first := &linkFixture{}
		attempts := 0
		session, err := NewHubSession(func(ctx context.Context) (HubSessionClient, error) {
			if attempts++; attempts == 1 {
				return first, nil
			}
			return nil, transport.Connect(ctx)
		}, quickPolicy(), WithSettle(0))
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close(context.Background())
		if _, err := session.Ask(context.Background(), "first", quickAsk); err != nil {
			t.Fatal(err)
		}
		first.kill()
		began := time.Now()
		_, err = session.Ask(context.Background(), "second", quickAsk)
		if !errors.Is(err, ErrCleartextRefused) || time.Since(began) > 2*time.Second {
			t.Fatalf("took %v (%v), want the refusal at once", time.Since(began), err)
		}
		if attempts != 2 || dials.Load() != 0 {
			t.Fatalf("%d attempts and %d dials, want two attempts and no dial", attempts, dials.Load())
		}
	})
}

func TestHealthNamesTheCleartextRefusal(t *testing.T) {
	transport, _, accessKey := cleartextTransport("ws://hub.example:5678/ws")
	client := &Client{Identity: transport.Identity, Transport: transport, ConnectTimeout: 5 * time.Second}
	if err := client.Connect(context.Background()); !errors.Is(err, ErrCleartextRefused) {
		t.Fatalf("Connect = %v, want the cleartext refusal", err)
	}
	// The error of HealthcheckContext is for a hub that refused; no hub was asked.
	health, err := client.HealthcheckContext(context.Background())
	if err != nil {
		t.Fatalf("HealthcheckContext = %v", err)
	}
	if health.Connected || health.HandshakeComplete {
		t.Fatalf("health after a refusal: %+v", health)
	}
	for _, reason := range []string{health.LastError, health.Connection.LastError} {
		if !strings.Contains(reason, "refusing ws:// to hub.example"+cleartextRefusal) || strings.Contains(reason, accessKey) {
			t.Fatalf("the health's reason reads %q", reason)
		}
	}
}

// ws:// to this machine is allowed because the key does not leave it, so no
// proxy may carry it. Go skips one for "localhost" in lower case only.
func TestACleartextLoopbackLinkTakesNoProxy(t *testing.T) {
	original := websocket.DefaultDialer
	defer func() { websocket.DefaultDialer = original }()
	asked := &atomic.Int32{}
	proxied := *original
	proxied.Proxy = func(*http.Request) (*url.URL, error) {
		asked.Add(1)
		return url.Parse("http://proxy.example:3128")
	}
	websocket.DefaultDialer = &proxied

	for endpoint, want := range map[string]struct {
		allow   bool
		proxied bool
	}{
		"ws://LOCALHOST:5678/ws":   {proxied: false},
		"ws://localhost:5678/ws":   {proxied: false},
		"ws://127.0.0.1:5678/ws":   {proxied: false},
		"ws://[::1]:5678/ws":       {proxied: false},
		"ws://hub.example:5678/ws": {allow: true, proxied: true},
		"wss://localhost:5678/ws":  {proxied: true},
	} {
		asked.Store(0)
		transport, dials, _ := cleartextTransport(endpoint)
		transport.AllowCleartext = want.allow
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := transport.Connect(ctx)
		cancel()
		if !errors.Is(err, ErrConnection) || dials.Load() == 0 {
			t.Fatalf("%s: Connect = %v after %d dials, want the dial's own failure", endpoint, err, dials.Load())
		}
		if got := asked.Load() > 0; got != want.proxied {
			t.Fatalf("%s: proxy used = %v, want %v", endpoint, got, want.proxied)
		}
	}
}
