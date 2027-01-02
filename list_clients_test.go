package thalovant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
)

// ListClients is the Python reference's list_clients: GET /v1/clients with the
// bearer token, limit always sent, hub_id, cursor and owner_id only when they
// say something, include_spec only to switch the spec off.

// clientListBody stands in for the API's answer. The reference documents no
// member of it, so these names are made up on purpose: the test only shows
// the answer comes back whole.
const clientListBody = `{"synthetic_rows":[{"id":"c-1","nested":{"kept":true}}],"synthetic_next":"page-2"}`

// clientListCalls is what a listClientsServer was asked.
type clientListCalls struct {
	mu   sync.Mutex
	seen []*http.Request
}

func (c *clientListCalls) all() []*http.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*http.Request(nil), c.seen...)
}

// listClientsServer answers every request with status and body, and records
// what it was asked.
func listClientsServer(t *testing.T, status int, body string) (*ControlPlane, *clientListCalls) {
	t.Helper()
	calls := &clientListCalls{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.mu.Lock()
		calls.seen = append(calls.seen, r)
		calls.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return NewControlPlane(server.URL, "synthetic-token"), calls
}

func TestListClientsSendsTheReferenceRequest(t *testing.T) {
	yes, no := true, false
	for name, test := range map[string]struct {
		opts ClientListOptions
		want url.Values
	}{
		"nothing asked": {
			opts: ClientListOptions{},
			want: url.Values{"limit": {"100"}},
		},
		"everything asked": {
			opts: ClientListOptions{HubID: "hub/é 1", Limit: 25, Cursor: "page=2&x", OwnerID: "Zoé Bérubé", IncludeSpec: &no},
			want: url.Values{"limit": {"25"}, "hub_id": {"hub/é 1"}, "cursor": {"page=2&x"}, "owner_id": {"Zoé Bérubé"}, "include_spec": {"false"}},
		},
		"spec asked for is the default": {
			opts: ClientListOptions{HubID: "hub-1", IncludeSpec: &yes},
			want: url.Values{"limit": {"100"}, "hub_id": {"hub-1"}},
		},
		"blank filters are not sent": {
			opts: ClientListOptions{HubID: "  ", Cursor: "\t", OwnerID: " "},
			want: url.Values{"limit": {"100"}},
		},
		"a limit below one is the default": {
			opts: ClientListOptions{Limit: -5},
			want: url.Values{"limit": {"100"}},
		},
	} {
		control, calls := listClientsServer(t, http.StatusOK, clientListBody)
		listed, err := control.ListClients(context.Background(), test.opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		seen := calls.all()
		if len(seen) != 1 {
			t.Fatalf("%s: %d requests, want 1", name, len(seen))
		}
		request := seen[0]
		if request.Method != http.MethodGet || request.URL.Path != "/v1/clients" {
			t.Fatalf("%s: asked %s %s", name, request.Method, request.URL.Path)
		}
		if got := request.URL.Query(); !reflect.DeepEqual(got, test.want) {
			t.Fatalf("%s: query %v, want %v", name, got, test.want)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer synthetic-token" {
			t.Fatalf("%s: authorization header %q", name, got)
		}
		if request.ContentLength != 0 {
			t.Fatalf("%s: a listing sent a body of %d bytes", name, request.ContentLength)
		}
		want := map[string]any{
			"synthetic_rows": []any{map[string]any{"id": "c-1", "nested": map[string]any{"kept": true}}},
			"synthetic_next": "page-2",
		}
		if !reflect.DeepEqual(listed, want) {
			t.Fatalf("%s: answer %v, want the API's object as sent", name, listed)
		}
	}
}

func TestListClientsMapsRefusalsLikeItsNeighbours(t *testing.T) {
	for status, isAuth := range map[int]bool{
		http.StatusUnauthorized:        true,
		http.StatusForbidden:           false,
		http.StatusNotFound:            false,
		http.StatusUnprocessableEntity: false,
		http.StatusInternalServerError: false,
	} {
		control, _ := listClientsServer(t, status, `{"detail":"synthetic refusal","code":"synthetic_code"}`)
		listed, err := control.ListClients(context.Background(), ClientListOptions{})
		var apiErr *APIError
		if listed != nil || !errors.As(err, &apiErr) {
			t.Fatalf("HTTP %d: got %v, %v; want an *APIError", status, listed, err)
		}
		if apiErr.StatusCode != status || apiErr.Code != "synthetic_code" || apiErr.ProblemDetail != "synthetic refusal" {
			t.Fatalf("HTTP %d: %+v", status, apiErr)
		}
		if !errors.Is(err, ErrAPI) || errors.Is(err, ErrAuth) != isAuth {
			t.Fatalf("HTTP %d: ErrAPI %v, ErrAuth %v", status, errors.Is(err, ErrAPI), errors.Is(err, ErrAuth))
		}
	}
	control, _ := listClientsServer(t, http.StatusForbidden, `{"detail":"Insufficient scopes"}`)
	if _, err := control.ListClients(context.Background(), ClientListOptions{}); !errors.Is(err, ErrAuth) {
		t.Fatalf("a missing scope is %v, want ErrAuth", err)
	}
}

func TestListClientsRefusesAnAnswerThatIsNotAnObject(t *testing.T) {
	for _, body := range []string{`<html>not json</html>`, `[{"id":"c-1"}]`} {
		control, _ := listClientsServer(t, http.StatusOK, body)
		listed, err := control.ListClients(context.Background(), ClientListOptions{})
		var apiErr *APIError
		if listed != nil || !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusOK || apiErr.Detail != "invalid JSON response" {
			t.Fatalf("%s: got %v, %v", body, listed, err)
		}
	}
	control, _ := listClientsServer(t, http.StatusOK, "")
	listed, err := control.ListClients(context.Background(), ClientListOptions{})
	if err != nil || listed == nil || len(listed) != 0 {
		t.Fatalf("an empty answer: got %v, %v; want an empty object", listed, err)
	}
}

func TestListClientsNeedsATokenAndALiveContext(t *testing.T) {
	control, calls := listClientsServer(t, http.StatusOK, clientListBody)
	control.AccessToken = ""
	if _, err := control.ListClients(context.Background(), ClientListOptions{}); !errors.Is(err, ErrAPI) {
		t.Fatalf("without a token: %v", err)
	}
	control.AccessToken = "synthetic-token"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := control.ListClients(ctx, ClientListOptions{}); !errors.Is(err, ErrAPI) || !errors.Is(err, context.Canceled) {
		t.Fatalf("with a cancelled context: %v", err)
	}
	if seen := calls.all(); len(seen) != 0 {
		t.Fatalf("%d requests reached the API, want none", len(seen))
	}
}
