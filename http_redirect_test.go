package thalovant

// The HTTP transport follows no redirect, whichever client it is given and
// whenever it is given.
//
// Every request of the transport has the access key in its URL. Connect keeps
// a copy of the client that follows no redirect, but HTTPClient is an exported
// field, and a client assigned after Connect used to be used as it was. These
// tests answer each request with a redirect from a transport that opens no
// connection, and count what the client then asks for.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const redirectTestHub = "https://hub.redirect.test:8443"

// redirectingHub answers the first request with a redirect and any later one,
// which only a client that followed it would send, as a hub answers a request
// it took. Code that follows therefore succeeds, and is caught by the count.
type redirectingHub struct {
	mu       sync.Mutex
	status   int
	location string
	seen     []string
}

func (h *redirectingHub) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, r.Method+" "+r.URL.String())
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	if len(h.seen) == 1 {
		return &http.Response{
			StatusCode: h.status, Status: fmt.Sprintf("%d %s", h.status, http.StatusText(h.status)),
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header:  http.Header{"Location": {h.location}},
			Body:    io.NopCloser(strings.NewReader("")),
			Request: r,
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK",
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:  http.Header{"Content-Type": {"application/json"}},
		Body:    io.NopCloser(strings.NewReader(`{"status":"message sent","messages":[]}`)),
		Request: r,
	}, nil
}

func (h *redirectingHub) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

// redirectTargets are where a redirect can point: another host, the same host
// without TLS, the same host, and an address net/http cannot parse that
// repeats the request's query, key included. net/http puts such an address
// into its error, whole, before it asks any redirect policy.
var redirectTargets = []struct{ name, location, mark string }{
	{"another host", "https://elsewhere.redirect.test/taken?from=hub", "elsewhere.redirect.test"},
	{"the same host without TLS", "http://hub.redirect.test:8443/taken", "/taken"},
	{"the same host", "/taken-on-the-same-host", "/taken-on-the-same-host"},
	{"an address that cannot be parsed", "https://elsewhere.redirect.test/%zz?authorization={authorization}", "elsewhere.redirect.test"},
}

// redirectLocation is a target's address, with the query of the transport's
// own requests where the target repeats it.
func redirectLocation(location string, transport *HTTPTransport) string {
	return strings.ReplaceAll(location, "{authorization}", url.QueryEscape(transport.Authorization()))
}

var redirectStatuses = []int{
	http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
	http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
}

// redirectClients are the clients a transport can be given: one with no
// policy of its own, which is what net/http and the SDK start from, and a
// caller's with a policy that allows every redirect.
func redirectClients(hub http.RoundTripper) map[string]func() (*http.Client, *int) {
	return map[string]func() (*http.Client, *int){
		"a client with no redirect policy": func() (*http.Client, *int) {
			return &http.Client{Transport: hub}, nil
		},
		"a caller's client that allows redirects": func() (*http.Client, *int) {
			asked := 0
			return &http.Client{Transport: hub, CheckRedirect: func(*http.Request, []*http.Request) error {
				asked++
				return nil
			}}, &asked
		},
	}
}

func redirectTestIdentity(endpoint string) Identity {
	return Identity{
		AccessKey: "zoé-access-key-must-stay-home", Password: "bérubé-password-must-stay-home",
		DefaultMaster: endpoint, DefaultPort: 8443, DataPlaneEndpoints: HubDataPlaneEndpoints{HTTPS: endpoint},
	}
}

// requireNoSecretOrTarget fails when an error names the key, the password,
// the authorization value the URL carries, or where the redirect pointed.
func requireNoSecretOrTarget(t *testing.T, err error, transport *HTTPTransport, location, mark string) {
	t.Helper()
	text := err.Error()
	for _, secret := range []string{
		transport.Identity.AccessKey, transport.Identity.Password,
		transport.Authorization(), url.QueryEscape(transport.Authorization()),
		"authorization=", location, mark, "Location",
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("the error names %q: %s", secret, text)
		}
	}
}

func TestHTTPTransportFollowsNoRedirectOnAnyClient(t *testing.T) {
	for _, status := range redirectStatuses {
		for _, target := range redirectTargets {
			for _, call := range []struct{ method, path string }{
				{http.MethodPost, "/send_message"}, {http.MethodGet, "/get_messages"},
				{http.MethodGet, "/get_binary_messages"}, {http.MethodPost, "/disconnect"},
			} {
				hub := &redirectingHub{status: status, location: target.location}
				for name, build := range redirectClients(hub) {
					t.Run(fmt.Sprintf("%d to %s, %s %s, %s", status, target.name, call.method, call.path, name), func(t *testing.T) {
						client, asked := build()
						transport := NewHTTPTransport(redirectTestIdentity(redirectTestHub))
						location := redirectLocation(target.location, transport)
						hub.mu.Lock()
						hub.seen = nil
						hub.location = location
						hub.mu.Unlock()
						// Assigned with no Connect before it: nothing has copied it.
						transport.HTTPClient = client
						form := url.Values{}
						if call.method == http.MethodPost {
							form.Set("message", "{}")
						}
						body, err := transport.request(context.Background(), call.method, call.path, form)
						if err == nil {
							t.Fatalf("a redirect was taken for the hub's answer: %v", body)
						}
						if !errors.Is(err, ErrConnection) || errors.Is(err, ErrHubRefused) {
							t.Fatalf("a redirect is a failed connection, not %v", err)
						}
						if !strings.Contains(err.Error(), fmt.Sprintf("status %d", status)) {
							t.Fatalf("the error does not say what the hub answered: %v", err)
						}
						requireNoSecretOrTarget(t, err, transport, location, target.mark)
						seen := hub.requests()
						if len(seen) != 1 || !strings.HasPrefix(seen[0], call.method+" "+transport.BaseURL()+call.path+"?") {
							t.Fatalf("the hub's address is asked once and nothing else is: %q", seen)
						}
						// The caller's client is used, not changed.
						if transport.HTTPClient != client {
							t.Fatal("the transport replaced the caller's client")
						}
						if asked == nil {
							if client.CheckRedirect != nil {
								t.Fatal("the caller's client was given a redirect policy")
							}
							return
						}
						if *asked != 0 {
							t.Fatalf("the caller's redirect policy was asked %d times", *asked)
						}
						if client.CheckRedirect == nil || client.CheckRedirect(nil, nil) != nil || *asked != 1 {
							t.Fatal("the caller's redirect policy was replaced")
						}
					})
				}
			}
		}
	}
}

// A client swapped in on a live session: the send and the poll that follow
// the swap are the requests the fix is for.
func TestAClientAssignedAfterConnectFollowsNoRedirect(t *testing.T) {
	for _, target := range redirectTargets {
		for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			for _, use := range []string{"send", "poll"} {
				t.Run(fmt.Sprintf("%d to %s, %s", status, target.name, use), func(t *testing.T) {
					fixture := newHTTPNoiseFixture(t)
					transport := fixture.transport(t)
					if err := transport.Connect(context.Background()); err != nil {
						t.Fatal(err)
					}
					if !transport.IsHandshakeComplete() {
						t.Fatal("the session is not ready")
					}
					location := redirectLocation(target.location, transport)
					if strings.HasPrefix(location, "http://hub.redirect.test") {
						// The same host as the hub that was connected to.
						location = "http://" + strings.TrimPrefix(fixture.server.URL, "https://") + "/taken"
					}
					hub := &redirectingHub{status: status, location: location}
					asked := 0
					swapped := &http.Client{Transport: hub, CheckRedirect: func(*http.Request, []*http.Request) error {
						asked++
						return nil
					}}
					transport.HTTPClient = swapped
					var err error
					if use == "send" {
						err = transport.EmitBus(context.Background(), "echo", Data{}, Context{})
					} else {
						err = transport.PollOnce(context.Background())
					}
					if err == nil {
						t.Fatal("a redirect was taken for the hub's answer")
					}
					if !errors.Is(err, ErrConnection) {
						t.Fatalf("a redirect is a failed connection, not %v", err)
					}
					if !strings.Contains(err.Error(), fmt.Sprintf("status %d", status)) {
						t.Fatalf("the error does not say what the hub answered: %v", err)
					}
					requireNoSecretOrTarget(t, err, transport, location, target.mark)
					seen := hub.requests()
					if len(seen) != 1 || !strings.Contains(seen[0], " "+fixture.server.URL+"/") {
						t.Fatalf("the hub's address is asked once and nothing else is: %q", seen)
					}
					if asked != 0 {
						t.Fatalf("the swapped client's redirect policy was asked %d times", asked)
					}
					health := transport.Healthcheck()
					if health.Connected {
						t.Fatal("the link still counts as up after a redirect")
					}
					// What the health check and the connection info serialize.
					if health.LastError != "" {
						requireNoSecretOrTarget(t, errors.New(health.LastError), transport, location, target.mark)
					}
					requireNoSecretOrTarget(t, errors.New(transport.ConnectionInfo().LastError+" "), transport, location, target.mark)
				})
			}
		}
	}
}

func TestWithoutRedirectsLeavesTheClientAlone(t *testing.T) {
	before := http.DefaultClient.CheckRedirect
	scoped := withoutRedirects(nil)
	if scoped == http.DefaultClient {
		t.Fatal("the process-wide client was handed back, not a copy")
	}
	if fmt.Sprintf("%p", http.DefaultClient.CheckRedirect) != fmt.Sprintf("%p", before) {
		t.Fatal("the process-wide client was given a redirect policy")
	}
	if scoped.CheckRedirect == nil || !errors.Is(scoped.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("the copy still follows redirects")
	}
	if through, ok := scoped.Transport.(noLocation); !ok || through.next != http.DefaultTransport {
		t.Fatal("the copy does not send through the process-wide transport")
	}
	if scoped.Jar != http.DefaultClient.Jar || scoped.Timeout != http.DefaultClient.Timeout {
		t.Fatal("the copy does not share the client's jar and timeout")
	}

	hub := &redirectingHub{status: http.StatusFound, location: "/taken"}
	own := &http.Client{Transport: hub}
	copied := withoutRedirects(own)
	if copied == own || own.CheckRedirect != nil || own.Transport != http.RoundTripper(hub) {
		t.Fatal("the caller's client was changed")
	}
	if through, ok := copied.Transport.(noLocation); !ok || through.next != http.RoundTripper(hub) {
		t.Fatal("the copy does not send through the caller's transport")
	}
	// The answer reaches the copy's caller without the address it named.
	answer, err := copied.Get(redirectTestHub + "/x")
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusFound || answer.Header.Get("Location") != "" || len(hub.requests()) != 1 {
		t.Fatalf("status %d, Location %q, requests %q", answer.StatusCode, answer.Header.Get("Location"), hub.requests())
	}
}
