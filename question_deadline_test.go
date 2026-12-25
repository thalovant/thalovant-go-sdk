package thalovant

// One question, one deadline: a timeout covers the whole call, the time a
// question may wait for a dropped link is one window, and a question that ran
// out of time in line says nothing against a link others use.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// scriptedTransport is a link a test takes up and down. connect and emit are
// asked first, when set.
type scriptedTransport struct {
	*dispatchTransport
	up          atomic.Bool
	disconnects atomic.Int32
	questions   atomic.Int32
	connect     func() error
	emit        func(eventType string) error
}

func newScriptedTransport(up bool) *scriptedTransport {
	transport := &scriptedTransport{dispatchTransport: &dispatchTransport{WSSTransport: NewWSSTransport(Identity{}), emitted: make(chan emittedQuery, 8)}}
	transport.up.Store(up)
	return transport
}
func (t *scriptedTransport) Healthcheck() TransportHealth {
	return TransportHealth{Connected: t.up.Load(), HandshakeComplete: t.up.Load()}
}
func (t *scriptedTransport) ConnectionInfo() TransportConnectionInfo {
	if t.up.Load() {
		return TransportConnectionInfo{Phase: ConnectionReady}
	}
	return TransportConnectionInfo{Phase: ConnectionError}
}
func (t *scriptedTransport) Connect(context.Context) error {
	if t.connect != nil {
		if err := t.connect(); err != nil {
			return err
		}
	}
	t.up.Store(true)
	return nil
}
func (t *scriptedTransport) Disconnect(context.Context) error {
	t.disconnects.Add(1)
	t.up.Store(false)
	return nil
}
func (t *scriptedTransport) EmitBus(_ context.Context, eventType string, _ Data, eventContext Context) error {
	if t.emit != nil {
		if err := t.emit(eventType); err != nil {
			return err
		}
	}
	if eventType == EventRecognizerLoopUtterance {
		t.questions.Add(1)
		t.streams.bus.publish(Event{Name: EventSpeak, Data: Data{"utterance": "done"}, Context: eventContext})
	}
	return nil
}

func questionSession(t *testing.T, connect func(context.Context) (HubSessionClient, error)) *HubSession {
	t.Helper()
	session, err := NewHubSession(connect, DefaultHubSessionPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	return session
}

// holdLink has another caller's event hold the client's send, and returns
// once it does. The returned function lets it go.
func holdLink(t *testing.T, client *Client, transport *scriptedTransport) (release func()) {
	t.Helper()
	started, held, sent := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	transport.emit = func(eventType string) error {
		if eventType == "somebody.else" {
			close(started)
			<-held
		}
		return nil
	}
	go func() { sent <- client.Emit(context.Background(), "somebody.else", Data{}, nil) }()
	<-started
	return func() {
		close(held)
		if err := <-sent; err != nil {
			t.Errorf("the other caller's event failed: %v", err)
		}
	}
}

func TestASessionQuestionsTimeoutCoversTheWaitForTheSession(t *testing.T) {
	client := &managedFixture{phase: ConnectionReady}
	entered, release := make(chan struct{}), make(chan struct{})
	client.ask = func() (Reply, error) { close(entered); <-release; return Reply{Text: "first"}, nil }
	session := questionSession(t, func(context.Context) (HubSessionClient, error) { return client, nil })
	first := make(chan error, 1)
	go func() {
		_, err := session.Ask(context.Background(), "first", quickAsk)
		first <- err
	}()
	<-entered
	second := make(chan error, 1)
	go func() {
		_, err := session.Ask(context.Background(), "second", askWithin(100*time.Millisecond))
		second <- err
	}()
	select {
	case err := <-second:
		if !errors.Is(err, ErrTimeout) {
			t.Errorf("err = %v, want ErrTimeout", err)
		}
	case <-time.After(time.Second):
		t.Error("a question with a 100 ms timeout still waited for the session after 1 s")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("the question that held the session failed: %v", err)
	}
	if client.asked != 1 || client.closed != 0 {
		t.Fatalf("asked %d times, closed %d times; want 1 and 0", client.asked, client.closed)
	}
}

func TestASessionQuestionsTimeoutCoversTheDial(t *testing.T) {
	session := questionSession(t, func(ctx context.Context) (HubSessionClient, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
			return nil, ErrConnection
		}
	})
	began := time.Now()
	_, err := session.Ask(context.Background(), "hello", askWithin(100*time.Millisecond))
	if !errors.Is(err, ErrTimeout) || time.Since(began) > time.Second {
		t.Fatalf("took %v (%v), want ErrTimeout after 100 ms", time.Since(began), err)
	}
}

func TestALinkThatCameUpTooLateForAQuestionIsKept(t *testing.T) {
	client := &managedFixture{phase: ConnectionReady}
	session := questionSession(t, func(context.Context) (HubSessionClient, error) {
		time.Sleep(200 * time.Millisecond)
		return client, nil
	})
	if _, err := session.Ask(context.Background(), "hello", askWithin(100*time.Millisecond)); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if client.asked != 0 || client.closed != 0 || !session.Held() {
		t.Fatalf("asked %d, closed %d, held %t; want the healthy link kept and nothing asked", client.asked, client.closed, session.Held())
	}
}

func TestAQuestionThatTimedOutInLineKeepsTheLink(t *testing.T) {
	transport := newScriptedTransport(true)
	client := &Client{Transport: transport}
	session := questionSession(t, func(context.Context) (HubSessionClient, error) { return client, nil })
	if _, err := session.Ask(context.Background(), "first", quickAsk); err != nil {
		t.Fatal(err)
	}
	release := holdLink(t, client, transport)
	// Let go whatever Ask does, or a session that closes the link waits for it.
	timer := time.AfterFunc(400*time.Millisecond, release)
	defer timer.Stop()
	if _, err := session.Ask(context.Background(), "second", askWithin(100*time.Millisecond)); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	time.Sleep(600 * time.Millisecond)
	if transport.disconnects.Load() != 0 || !session.Held() {
		t.Fatalf("disconnects %d, held %t: a question that never left its queue took the link down", transport.disconnects.Load(), session.Held())
	}
	if transport.questions.Load() != 1 {
		t.Fatalf("the hub heard %d questions, want 1: the second had timed out", transport.questions.Load())
	}
}

func TestTheRecoveryWindowIsSharedByTheSessionAndItsClient(t *testing.T) {
	first := &managedFixture{phase: ConnectionReady}
	var began time.Time
	transport := newScriptedTransport(true)
	transport.emit = func(string) error {
		// The link goes before the first byte, and stays away.
		transport.up.Store(false)
		return notSent(ErrConnection)
	}
	transport.connect = func() error { return ErrConnection }
	dials := 0
	session := questionSession(t, func(context.Context) (HubSessionClient, error) {
		dials++
		switch {
		case dials == 1:
			return first, nil
		case time.Since(began) < 3*time.Second:
			return nil, ErrConnection
		}
		client := &Client{Transport: transport}
		return client, client.Connect(context.Background())
	})
	if _, err := session.Ask(context.Background(), "first", quickAsk); err != nil {
		t.Fatal(err)
	}
	first.phase = ConnectionClosed
	began = time.Now()
	_, err := session.Ask(context.Background(), "second", askWithin(20*time.Second))
	if took := time.Since(began); err == nil || took < 5*time.Second || took > 7*time.Second {
		t.Fatalf("gave up after %v (%v), want one window of 6 s", took, err)
	}
}

func TestAQuestionIsNotSentAfterItsWindowBehindAnotherSend(t *testing.T) {
	transport := newScriptedTransport(true)
	client := &Client{Transport: transport}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	release, other := make(chan struct{}), make(chan error, 1)
	var died atomic.Bool
	var before atomic.Int32
	transport.emit = func(eventType string) error {
		if eventType == "somebody.else" {
			<-release
			return nil
		}
		if died.CompareAndSwap(false, true) {
			transport.up.Store(false)
			return notSent(ErrConnection)
		}
		return nil
	}
	transport.connect = func() error {
		// The link that died was closed; count from the one that comes back,
		// which another caller is in line for.
		before.Store(transport.disconnects.Load())
		go func() { other <- client.Emit(context.Background(), "somebody.else", Data{}, nil) }()
		time.Sleep(100 * time.Millisecond)
		return nil
	}
	timer := time.AfterFunc(7*time.Second, func() { close(release) })
	defer timer.Stop()
	began := time.Now()
	_, err := client.AskWithOptions(context.Background(), "turn on the lamp", askWithin(20*time.Second))
	if took := time.Since(began); err == nil || took > 6800*time.Millisecond {
		t.Errorf("ended after %v (%v), want an error when the 6 s window ends", took, err)
	}
	if err := <-other; err != nil {
		t.Errorf("the other caller's event failed: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if closed := transport.disconnects.Load() - before.Load(); transport.questions.Load() != 0 || closed != 0 {
		t.Fatalf("questions written %d, disconnects %d; want 0 and 0", transport.questions.Load(), closed)
	}
}

func TestAWaitThatEndsKeepsWhatANewerConnectionProved(t *testing.T) {
	transport := newScriptedTransport(true)
	client := &Client{Transport: transport}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.up.Store(false)
	var dials atomic.Int32
	transport.connect = func() error {
		// Away, up once inside the window, then away again.
		if dials.Add(1) != 2 {
			return ErrConnection
		}
		return nil
	}
	transport.emit = func(string) error {
		transport.up.Store(false)
		return notSent(ErrConnection)
	}
	if _, err := client.AskWithOptions(context.Background(), "first", askWithin(20*time.Second)); err == nil {
		t.Fatal("a question without a link succeeded")
	}
	began := time.Now()
	_, err := client.AskWithOptions(context.Background(), "second", askWithin(time.Second))
	if err == nil || time.Since(began) < 700*time.Millisecond {
		t.Fatalf("gave up after %v (%v): the link that came back was forgotten", time.Since(began), err)
	}
}

func TestCloseForgetsALinkThatWasStillConnecting(t *testing.T) {
	transport := newBlockedClientTransport()
	transport.connectStarted, transport.connectRelease = make(chan struct{}, 1), make(chan struct{})
	client := &Client{Transport: transport}
	connected, closed := make(chan error, 1), make(chan error, 1)
	go func() { connected <- client.Connect(context.Background()) }()
	awaitSignal(t, transport.connectStarted)
	go func() { closed <- client.Close(context.Background()) }()
	waitFor(t, func() bool { return client.closes.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	close(transport.connectRelease)
	if err := errors.Join(<-connected, <-closed); err != nil {
		t.Fatal(err)
	}
	away := newScriptedTransport(false)
	away.connect = func() error { return ErrConnection }
	client.Transport = away
	began := time.Now()
	_, err := client.AskWithOptions(context.Background(), "hello", askWithin(3*time.Second))
	if err == nil || time.Since(began) > time.Second {
		t.Fatalf("took %v (%v): a closed client still waits for its old link", time.Since(began), err)
	}
}
