package thalovant

// How an ask ends when nothing is said, against the vectors every SDK shares:
// contracts/conformance/no-reply-vectors.json in the Python SDK, vendored here
// unchanged and pinned by the parity contract. A turn the hub finished with
// nothing said is ErrNoReply, a kind of ErrTimeout; a hub that never said it
// finished is a plain ErrTimeout.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type noReplyCase struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	Events    []struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	} `json:"events"`
	Expect struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"expect"`
}

func loadNoReplyCases(t *testing.T, name string) []noReplyCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []noReplyCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Cases) == 0 {
		t.Fatal("no cases")
	}
	return vectors.Cases
}

// awaitSent waits for an ask or a query to be sent. A call that ends first, or
// a send that never comes, fails the test instead of blocking the suite.
func awaitSent[S, R any](t *testing.T, sent <-chan S, ended chan R) S {
	t.Helper()
	select {
	case value := <-sent:
		return value
	case result := <-ended:
		select {
		case value := <-sent:
			// Sent, and already over: hand the result back to the caller.
			ended <- result
			return value
		default:
			t.Fatalf("the call ended before it sent anything: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was sent")
	}
	panic("unreachable")
}

// runNoReplyCase sends one ask or query, delivers the case's events for it and
// then leaves the hub silent.
func runNoReplyCase(t *testing.T, vector noReplyCase, timeout time.Duration) (Reply, error) {
	t.Helper()
	type outcome struct {
		reply Reply
		err   error
	}
	done := make(chan outcome, 1)
	switch vector.Transport {
	case "bus":
		transport := newBlockedClientTransport()
		transport.ready.Store(true)
		go func() {
			reply, err := (&Client{Transport: transport}).Ask(context.Background(), "stop", RequestOptions{Timeout: timeout})
			done <- outcome{reply, err}
		}()
		sent := awaitSent(t, transport.emitted, done)
		for _, event := range vector.Events {
			transport.streams.bus.publish(Event{Name: event.Type, Data: Data(event.Data), Context: sent.context})
		}
	case "query":
		transport := &queryDispatchTransport{blockedClientTransport: newBlockedClientTransport(), sent: make(chan HiveMessage, 1)}
		transport.ready.Store(true)
		go func() {
			reply, err := (&Client{Transport: transport}).Query(context.Background(), "stop", QueryOptions{Timeout: timeout, QueryID: "owned"})
			done <- outcome{reply, err}
		}()
		awaitSent(t, transport.sent, done)
		for _, event := range vector.Events {
			transport.streams.hive.publish(HiveMessage{MsgType: "query", Metadata: map[string]any{"query_id": "owned"}, Payload: map[string]any{"type": event.Type, "data": event.Data, "context": map[string]any{}}})
		}
	default:
		t.Fatalf("unknown transport %q", vector.Transport)
	}
	result := <-done
	return result.reply, result.err
}

func TestAnAskEndsTheWayItsVectorNames(t *testing.T) {
	for _, vector := range loadNoReplyCases(t, "no-reply-vectors.json") {
		t.Run(vector.Name, func(t *testing.T) {
			reply, err := runNoReplyCase(t, vector, 500*time.Millisecond)
			switch vector.Expect.Kind {
			case "reply":
				if err != nil || reply.Text != vector.Expect.Text {
					t.Fatalf("reply = %q, %v; want %q", reply.Text, err, vector.Expect.Text)
				}
			case "no_reply":
				if !errors.Is(err, ErrNoReply) || !errors.Is(err, ErrTimeout) {
					t.Fatalf("want ErrNoReply, still an ErrTimeout: %v", err)
				}
			case "timeout":
				if !errors.Is(err, ErrTimeout) || errors.Is(err, ErrNoReply) {
					t.Fatalf("the hub never answered, want a plain ErrTimeout: %v", err)
				}
				if strings.Contains(err.Error(), "finished") {
					t.Fatalf("a hub that never answered did not finish: %v", err)
				}
			case "unanswered":
				var unanswered *UnansweredError
				if !errors.As(err, &unanswered) || errors.Is(err, ErrTimeout) {
					t.Fatalf("want UnansweredError, got %T %v", err, err)
				}
			default:
				t.Fatalf("unknown kind %q", vector.Expect.Kind)
			}
		})
	}
}

// The turn can be closed by the wait for late speech or by the deadline: the
// hub said it was over either way, and a deadline is still reported to a
// caller that asks about it.
func TestAHandledTurnIsNoReplyWhicheverWindowEndsIt(t *testing.T) {
	for name, window := range map[string]struct {
		timeout, empty time.Duration
		deadline       bool
	}{
		"the empty-reply window": {5 * time.Second, 20 * time.Millisecond, false},
		"the deadline":           {500 * time.Millisecond, 5 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			transport := newBlockedClientTransport()
			transport.ready.Store(true)
			client := &Client{Transport: transport}
			ask := func() (chan error, emittedQuery) {
				errs := make(chan error, 1)
				go func() {
					_, err := client.AskWithOptions(context.Background(), "stop", AskOptions{RequestOptions: RequestOptions{Timeout: window.timeout, SessionID: "kitchen"}, EmptyReplyWait: window.empty})
					errs <- err
				}()
				return errs, awaitSent(t, transport.emitted, errs)
			}
			errs, sent := ask()
			handled := Context(deepCopyMap(sent.context))
			handled["session"] = map[string]any{"session_id": "kitchen", "converse_handlers": []any{"skill.timer"}}
			transport.streams.bus.publish(Event{Name: EventUtteranceHandled, Context: handled})
			err := <-errs
			if !errors.Is(err, ErrNoReply) || !errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) != window.deadline {
				t.Fatalf("deadline %v: %v", window.deadline, err)
			}
			// The link is kept after this error, so the next ask must carry
			// what the handled turn said about the conversation.
			errs, sent = ask()
			session, _ := sent.context["session"].(map[string]any)
			if handlers, _ := session["converse_handlers"].([]any); len(handlers) != 1 || handlers[0] != "skill.timer" {
				t.Fatalf("the silent turn's conversation state was lost: %v", sent.context["session"])
			}
			<-errs
		})
	}
}

func TestAHubSessionKeepsItsLinkOnNoReplyAndDropsItOnSilence(t *testing.T) {
	transport := newBlockedClientTransport()
	transport.ready.Store(true)
	client := &Client{Transport: transport}
	built := 0
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) {
		built++
		return client, nil
	}, DefaultHubSessionPolicy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close(context.Background()) }()
	ask := func(timeout time.Duration, handled bool) error {
		errs := make(chan error, 1)
		go func() {
			_, err := session.Ask(context.Background(), "stop", AskOptions{RequestOptions: RequestOptions{Timeout: timeout}, EmptyReplyWait: 20 * time.Millisecond})
			errs <- err
		}()
		sent := awaitSent(t, transport.emitted, errs)
		if handled {
			transport.streams.bus.publish(Event{Name: EventUtteranceHandled, Context: sent.context})
		}
		return <-errs
	}
	for range 2 {
		if err := ask(5*time.Second, true); !errors.Is(err, ErrNoReply) {
			t.Fatalf("want ErrNoReply: %v", err)
		}
	}
	if !session.Held() || built != 1 || transport.disconnects.Load() != 0 {
		t.Fatalf("a hub that answered lost its link: held %v, built %d, disconnects %d", session.Held(), built, transport.disconnects.Load())
	}
	if err := ask(500*time.Millisecond, false); !errors.Is(err, ErrTimeout) || errors.Is(err, ErrNoReply) {
		t.Fatalf("want a plain timeout: %v", err)
	}
	if session.Held() || transport.disconnects.Load() != 1 {
		t.Fatalf("a silent hub kept its link: held %v, disconnects %d", session.Held(), transport.disconnects.Load())
	}
}
