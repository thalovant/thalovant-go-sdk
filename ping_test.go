package thalovant

import (
	"bytes"
	"context"
	"net"
	"runtime/pprof"
	"testing"
	"time"
)

const (
	askSoon  = 60 * time.Millisecond
	waitABit = 60 * time.Millisecond
)

// pinging is a client of the hub that asks for a sign of life early.
func (h *settleHub) pinging(t *testing.T, stateDir string) (*Client, *WSSTransport) {
	t.Helper()
	client := h.client(t, stateDir)
	transport := client.Transport.(*WSSTransport)
	transport.askAfter, transport.askWait = askSoon, waitABit
	return client, transport
}

func (h *settleHub) counts() (pinged, connections int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pinged, h.connections
}

func linkUp(transport *WSSTransport) bool { return transport.Healthcheck().Connected }

func soon(t *testing.T, what string, done func() bool) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); !done(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal(what)
		}
	}
}

func TestAHubThatStopsAnsweringEndsTheLinkAndRunDialsAgain(t *testing.T) {
	hub, dir := newSettleHub(t, hubPlan{mute: true}), t.TempDir()
	var first *WSSTransport
	session, err := NewHubSession(func(ctx context.Context) (HubSessionClient, error) {
		client, transport := hub.pinging(t, dir)
		if first == nil {
			first = transport
		} else {
			transport.askAfter = time.Minute
		}
		return client, client.Connect(ctx)
	}, HubSessionPolicy{Retry: 10 * time.Millisecond, RetryCeiling: 10 * time.Millisecond, Probe: time.Minute, ProbeDown: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- session.Run(ctx) }()
	soon(t, "no new link", func() bool { _, connections := hub.counts(); return connections == 2 && session.Connected() })
	if health := first.Healthcheck(); health.LastError != errHubSilent.Error() {
		t.Fatalf("the first link ended with %q", health.LastError)
	}
	stop()
	<-ended
	_ = session.Close(context.Background())
}

func TestAHubThatAnswersPingsKeepsTheLink(t *testing.T) {
	hub := newSettleHub(t, hubPlan{})
	client, transport := hub.pinging(t, t.TempDir())
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	soon(t, "it was not asked", func() bool { pinged, _ := hub.counts(); return pinged >= 10 })
	if !linkUp(transport) {
		t.Fatalf("the link ended: %v", transport.Healthcheck().LastError)
	}
}

func TestAnythingTheHubSendsIsASignOfLife(t *testing.T) {
	hub := newSettleHub(t, hubPlan{mute: true, chatter: askSoon / 2})
	client, transport := hub.pinging(t, t.TempDir())
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * (askSoon + waitABit))
	if !linkUp(transport) {
		t.Fatalf("the link ended: %v", transport.Healthcheck().LastError)
	}
}

func TestABusyReaderIsNotASilentHub(t *testing.T) {
	hub := newSettleHub(t, hubPlan{answers: true})
	client, transport := hub.pinging(t, t.TempDir())
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.receiveMu.Lock()
	sent := make(chan error, 1)
	go func() { sent <- client.Emit(context.Background(), "test.said", Data{}, Context{}) }()
	time.Sleep(10 * (askSoon + waitABit))
	transport.receiveMu.Unlock()
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	pinged, _ := hub.counts()
	soon(t, "it was not asked again", func() bool { now, _ := hub.counts(); return now > pinged+2 })
	if !linkUp(transport) {
		t.Fatalf("the link ended: %v", transport.Healthcheck().LastError)
	}
}

// On Windows the clock can stand still from a question to its answer.
func TestAnAnswerWithinOneTickOfTheClockCounts(t *testing.T) {
	near, far := net.Pipe()
	defer near.Close()
	defer far.Close()
	now := time.Now()
	heard := &heardConn{Conn: near, last: now}
	_, times := heard.lastHeard()
	go func() { _, _ = far.Write([]byte("here")) }()
	if _, err := heard.Read(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	heard.last = now
	if answered, _ := heard.answered(times, now, waitABit); !answered {
		t.Fatal("it did not count")
	}
}

func TestNothingAsksOnceTheLinkIsClosed(t *testing.T) {
	hub := newSettleHub(t, hubPlan{})
	client, transport := hub.pinging(t, t.TempDir())
	transport.askAfter = time.Hour
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	asking := func() bool {
		var stacks bytes.Buffer
		_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
		return bytes.Contains(stacks.Bytes(), []byte("thalovant-go-sdk.keepAsking"))
	}
	if !asking() {
		t.Fatal("nothing asks")
	}
	if err := client.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	soon(t, "it still asks", func() bool { return !asking() })
}
