package thalovant

// The traps behind "a send that returns means the hub holds the session":
// the verdict belongs to one connection, the reader ends the settle window,
// and only the caller's own Close ends a wait quietly. The hub these tests
// use is settleHub (sent_means_accepted_test.go).

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// heldConn is a connection whose reader a test can keep from running, as a
// goroutine that is not scheduled is kept: the socket has the bytes, the
// reader does not.
type heldConn struct {
	net.Conn

	mu sync.Mutex
	// entry holds a Read before it looks at the socket; handed holds a Read
	// that has bytes, or a timeout, before it gives them up.
	entry, handed chan struct{}

	failWrites atomic.Bool
	// slowClose is how long Close takes, in nanoseconds.
	slowClose atomic.Int64
}

func (c *heldConn) holdEntry() {
	c.mu.Lock()
	c.entry = make(chan struct{})
	c.mu.Unlock()
}

func (c *heldConn) holdHanded() {
	c.mu.Lock()
	c.handed = make(chan struct{})
	c.mu.Unlock()
}

func (c *heldConn) release() {
	c.mu.Lock()
	for _, gate := range []*chan struct{}{&c.entry, &c.handed} {
		if *gate != nil {
			close(*gate)
			*gate = nil
		}
	}
	c.mu.Unlock()
}

func (c *heldConn) wait(gate *chan struct{}) {
	c.mu.Lock()
	held := *gate
	c.mu.Unlock()
	if held != nil {
		<-held
	}
}

func (c *heldConn) Read(p []byte) (int, error) {
	c.wait(&c.entry)
	n, err := c.Conn.Read(p)
	c.wait(&c.handed)
	return n, err
}

func (c *heldConn) Write(p []byte) (int, error) {
	if c.failWrites.Load() {
		return 0, errors.New("write: broken pipe")
	}
	return c.Conn.Write(p)
}

func (c *heldConn) Close() error {
	time.Sleep(time.Duration(c.slowClose.Load()))
	return c.Conn.Close()
}

// heldClient is a connected client of hub whose socket the test holds.
func heldClient(t *testing.T, hub *settleHub, stateDir string) (*Client, *heldConn) {
	t.Helper()
	client := hub.client(t, stateDir)
	var conn *heldConn
	client.Transport.(*WSSTransport).dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		conn = &heldConn{Conn: raw}
		return conn, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.release)
	return client, conn
}

func emitInBackground(client *Client) <-chan error {
	sent := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sent <- client.Emit(ctx, "skill.note", Data{}, nil)
	}()
	return sent
}

func TestAReaderKeptFromRunningDoesNotTurnARefusalIntoASend(t *testing.T) {
	// The hub's close is in the socket well inside the window. The reader is
	// kept from it until after the window has ended: a timer that looked at
	// the link then would have found it open.
	for _, tc := range []struct {
		name     string
		hold     func(*heldConn)
		plan     hubPlan
		heldFor  time.Duration
		pingsHub bool
	}{
		{
			name:    "the reader has the close and cannot hand it over",
			hold:    (*heldConn).holdHanded,
			plan:    hubPlan{closes: true, after: 2, code: websocket.ClosePolicyViolation},
			heldFor: DefaultHubSettle + 300*time.Millisecond,
		},
		{
			name:    "held until just after the window ends",
			hold:    (*heldConn).holdHanded,
			plan:    hubPlan{closes: true, after: 2, wait: DefaultHubSettle - 250*time.Millisecond},
			heldFor: DefaultHubSettle + 60*time.Millisecond,
		},
		{
			// The reader never got to the socket: its deadline passes with
			// the close unread, and only the second look finds it.
			name:     "the reader has not looked at the socket at all",
			hold:     (*heldConn).holdEntry,
			plan:     hubPlan{closes: true, after: 2, wait: 100 * time.Millisecond, code: websocket.ClosePolicyViolation, onNudge: true, pings: true},
			heldFor:  DefaultHubSettle + 300*time.Millisecond,
			pingsHub: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newSettleHub(t, tc.plan)
			stateDir := t.TempDir()
			client, conn := heldClient(t, hub, stateDir)
			connected := time.Now()
			tc.hold(conn)
			sent := emitInBackground(client)
			waitFor(t, func() bool { before, _ := hub.received(); return before == 1 })
			if tc.pingsHub {
				// The ping brings the reader back to the socket, where it is held.
				hub.nudge()
			}

			select {
			case err := <-sent:
				t.Fatalf("the send returned %v while the reader was held, %s after the connect", err, time.Since(connected))
			case <-time.After(time.Until(connected.Add(tc.heldFor))):
			}
			conn.release()

			select {
			case err := <-sent:
				assertKeyRejected(t, err, stateDir)
			case <-time.After(5 * time.Second):
				t.Fatal("the send did not end once the reader ran")
			}
		})
	}
}

func TestAFailedWriteLeavesTheVerdictToTheReader(t *testing.T) {
	// The hub has closed, and the write fails before the reader has handed
	// the close over. The failed write must not end the session as "gone, no
	// reason": the reader ends it, with the hub's refusal.
	hub := newSettleHub(t, hubPlan{closes: true, after: 1, code: websocket.ClosePolicyViolation, onNudge: true})
	stateDir := t.TempDir()
	client, conn := heldClient(t, hub, stateDir)
	conn.holdHanded()
	hub.nudge()
	time.Sleep(50 * time.Millisecond)
	conn.failWrites.Store(true)
	sent := emitInBackground(client)
	time.Sleep(80 * time.Millisecond)
	conn.release()

	select {
	case err := <-sent:
		assertKeyRejected(t, err, stateDir)
	case <-time.After(5 * time.Second):
		t.Fatal("the send did not end")
	}
}

func TestATeardownWakesTheWaitWhenItStartsNotWhenItsCleanupIsDone(t *testing.T) {
	hub := newSettleHub(t, hubPlan{})
	client, conn := heldClient(t, hub, t.TempDir())
	conn.slowClose.Store(int64(600 * time.Millisecond))
	sent := emitInBackground(client)
	waitFor(t, func() bool { before, _ := hub.received(); return before == 1 })

	torn := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(torn)
		_ = client.Transport.Disconnect(context.Background())
	}()

	select {
	case err := <-sent:
		if !errors.Is(err, ErrConnection) || errors.Is(err, ErrHubRefused) {
			t.Fatalf("want a connection error, got %T: %v", err, err)
		}
		if took := time.Since(started); took > 300*time.Millisecond {
			t.Fatalf("the send ended %s after the teardown began: it waited for the cleanup", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send did not end with the teardown")
	}
	<-torn
}

// writeOn writes one frame as Emit does and returns the link it went out on,
// leaving the wait for the hub's word to the test.
func writeOn(t *testing.T, client *Client) (link *hubLink, closes uint64, err error) {
	t.Helper()
	closes = client.closes.Load()
	ctx, sent := withSentLink(context.Background())
	err = client.Transport.EmitBus(ctx, "skill.note", Data{}, Context{})
	if link = sent.link.Load(); link == nil {
		t.Fatal("the transport did not say which link the frame went out on")
	}
	return link, closes, err
}

func TestARefusalAlreadyReadOutlivesTheCallersClose(t *testing.T) {
	// The write finishes, the hub's refusal is read and the caller closes the
	// client, all before the send looks: asked about "the current session" it
	// would find none, and the caller's close would make it "sent".
	hub := newSettleHub(t, hubPlan{closes: true, after: 2, code: websocket.ClosePolicyViolation})
	stateDir := t.TempDir()
	client := hub.connected(t, stateDir)
	link, closes, err := writeOn(t, client)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	<-link.settled
	if err := client.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	assertKeyRejected(t, client.confirmSent(context.Background(), link, closes, nil), stateDir)
}

func TestADropAlreadyReadOutlivesTheCallersClose(t *testing.T) {
	// The link dropped before the hub's word, and the reader read it. A Close
	// that begins after that did not end the link: it does not make the send
	// "sent".
	hub := newSettleHub(t, hubPlan{closes: true, after: 2, code: websocket.CloseInternalServerErr})
	client := hub.connected(t, t.TempDir())
	link, closes, err := writeOn(t, client)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	<-link.settled
	if err := client.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	err = client.confirmSent(context.Background(), link, closes, nil)

	if !errors.Is(err, ErrConnection) || errors.Is(err, ErrHubRefused) {
		t.Fatalf("want the drop the reader read, got %T: %v", err, err)
	}
}

func TestEachRefusedLinkKeepsItsOwnVerdict(t *testing.T) {
	hub := newSettleHub(t, hubPlan{closes: true, after: 2, code: websocket.ClosePolicyViolation})
	stateDir := t.TempDir()
	client := hub.connected(t, stateDir)
	first, closes, err := writeOn(t, client)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	<-first.settled

	// A second link, met with XX again and refused again. The transport has
	// moved on twice; a send that still holds the first link reads the first.
	if err := ForgetNoisePin(stateDir, "test-hub"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	second, _, err := writeOn(t, client)
	if err != nil {
		t.Fatalf("second write: %v", err)
	}
	<-second.settled
	if first == second {
		t.Fatal("two connections share one verdict")
	}
	if pattern := hub.lastPattern(); pattern != noisePatternXX {
		t.Fatalf("the second handshake was %s, want XX", pattern)
	}

	assertKeyRejected(t, client.confirmSent(ctx, first, closes, nil), stateDir)
	assertKeyRejected(t, client.confirmSent(ctx, second, closes, nil), stateDir)
}

func TestARedialDoesNotHandItsVerdictToAnEarlierSend(t *testing.T) {
	// The first link is taken down on this side with nothing heard from the
	// hub; the next one is KK and proven at once. The send on the first link
	// is not confirmed by it.
	hub := newSettleHub(t, hubPlan{})
	client := hub.connected(t, t.TempDir())
	first, closes, err := writeOn(t, client)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := client.Transport.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	if _, held, _ := client.Transport.(*WSSTransport).currentLink().verdict(); !held || hub.lastPattern() != noisePatternKK {
		t.Fatalf("the second link should be KK and proven; pattern %s, held %v", hub.lastPattern(), held)
	}

	err = client.confirmSent(ctx, first, closes, nil)

	if !errors.Is(err, ErrConnection) || errors.Is(err, ErrHubRefused) {
		t.Fatalf("want a connection error for the first link, got %T: %v", err, err)
	}
}

func TestHealthcheckContextGivesTheRefusalAsAnError(t *testing.T) {
	for _, closing := range refusalCloses {
		t.Run(closing.name, func(t *testing.T) {
			hub := newSettleHub(t, hubPlan{closes: true, after: 1, wait: 200 * time.Millisecond, code: closing.code})
			stateDir := t.TempDir()
			client := hub.connected(t, stateDir)

			health, err := client.HealthcheckContext(context.Background())

			assertKeyRejected(t, err, stateDir)
			if healthy(health) || health.TransportAlive || health.LastError != err.Error() {
				t.Fatalf("the health must read down, with the refusal as the reason: %+v", health)
			}
			// Asked again later, the answer is the same.
			again, err := client.HealthcheckContext(context.Background())
			assertKeyRejected(t, err, stateDir)
			if healthy(again) {
				t.Fatalf("a refused link read as healthy the second time: %+v", again)
			}
		})
	}
}

func TestHealthcheckContextDoesNotCallAnUnconfirmedLinkHealthy(t *testing.T) {
	hub := newSettleHub(t, hubPlan{})
	client := hub.connected(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	// The caller's time runs out inside the window: the link is up, and the
	// hub's word on it could not be had.
	health, err := client.HealthcheckContext(ctx)

	if err != nil {
		t.Fatalf("only a refusal is an error: %v", err)
	}
	if !health.Connected || health.HandshakeComplete || !strings.Contains(health.LastError, "not confirmed") {
		t.Fatalf("want connected and not confirmed, got %+v", health)
	}

	// With time to wait, the same link is confirmed by its silence.
	health, err = client.HealthcheckContext(context.Background())
	if err != nil || !healthy(health) || health.LastError != "" {
		t.Fatalf("want healthy, got %+v, %v", health, err)
	}
}

// redialledTransport is a transport whose connection is replaced under a
// health check: each call gets the next health and the next link, and the
// last of each stays.
type redialledTransport struct {
	*dispatchTransport

	mu     sync.Mutex
	health []TransportHealth
	links  []*hubLink
}

func (t *redialledTransport) Healthcheck() TransportHealth {
	t.mu.Lock()
	defer t.mu.Unlock()
	health := t.health[0]
	if len(t.health) > 1 {
		t.health = t.health[1:]
	}
	return health
}

func (t *redialledTransport) currentLink() *hubLink {
	t.mu.Lock()
	defer t.mu.Unlock()
	link := t.links[0]
	if len(t.links) > 1 {
		t.links = t.links[1:]
	}
	return link
}

func TestHealthcheckContextJudgesTheLinkThatIsCurrent(t *testing.T) {
	// The check starts on a link that is up. A redial replaces it under the
	// check, and the hub refuses the new one: the health is the new link's,
	// and so is the error.
	replaced := newHubLink()
	replaced.end(nil)
	refusal := clientKeyRejected("", Identity{})
	refused := newHubLink()
	refused.end(refusal)
	transport := &redialledTransport{
		dispatchTransport: &dispatchTransport{WSSTransport: NewWSSTransport(Identity{})},
		health:            []TransportHealth{{Connected: true, HandshakeComplete: true, TransportAlive: true}, {}},
		links:             []*hubLink{replaced, refused},
	}

	health, err := (&Client{Transport: transport}).HealthcheckContext(context.Background())

	if err != error(refusal) {
		t.Fatalf("want the refusal of the link that is current, got %T: %v", err, err)
	}
	if healthy(health) || health.LastError != refusal.Error() {
		t.Fatalf("the health must read down, with the refusal as the reason: %+v", health)
	}
}

func TestHealthcheckContextLeavesOtherTransportsAsTheyAre(t *testing.T) {
	// A transport of the caller's built around the WebSocket one, with its
	// own health: there is no link of ours to judge it by.
	wrapped := &dispatchTransport{WSSTransport: NewWSSTransport(Identity{})}
	health, err := (&Client{Transport: wrapped}).HealthcheckContext(context.Background())
	if err != nil || !healthy(health) {
		t.Fatalf("want the transport's own health, got %+v, %v", health, err)
	}
	// HTTP polling: the hub answers every request, and the health is the
	// transport's.
	polling := NewClient(Identity{})
	if health, err := polling.HealthcheckContext(context.Background()); err != nil || health != polling.Transport.Healthcheck() {
		t.Fatalf("want the transport's own health, got %+v, %v", health, err)
	}
}

func TestTheReaderCallsALinkQuietOnlyAfterLookingAgain(t *testing.T) {
	t.Run("silence after the window", func(t *testing.T) {
		near, far := net.Pipe()
		defer near.Close()
		defer far.Close()
		conn := &settleConn{Conn: near}
		quiet := make(chan time.Time, 1)
		started := time.Now()
		until := started.Add(80 * time.Millisecond)
		conn.watch(until, func() { quiet <- time.Now() })
		read := make(chan string, 1)
		go func() {
			buffer := make([]byte, 16)
			n, _ := conn.Read(buffer)
			read <- string(buffer[:n])
		}()

		select {
		case at := <-quiet:
			if at.Before(until) {
				t.Fatalf("called quiet %s before the window ended", until.Sub(at))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("never called quiet")
		}
		// The read goes on after it, with no deadline left behind.
		time.Sleep(2 * settleConfirm)
		go func() { _, _ = far.Write([]byte("later")) }()
		select {
		case got := <-read:
			if got != "later" {
				t.Fatalf("read %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the read did not go on after the window")
		}
	})
	t.Run("bytes that were there are read first", func(t *testing.T) {
		near, far := net.Pipe()
		defer near.Close()
		defer far.Close()
		conn := &settleConn{Conn: near}
		var called atomic.Bool
		// The window ended before the reader got here.
		conn.watch(time.Now().Add(-time.Second), func() { called.Store(true) })
		go func() { _, _ = far.Write([]byte("close")) }()
		time.Sleep(20 * time.Millisecond)

		buffer := make([]byte, 16)
		n, err := conn.Read(buffer)

		if err != nil || string(buffer[:n]) != "close" {
			t.Fatalf("read %q, %v", buffer[:n], err)
		}
		if called.Load() {
			t.Fatal("called the link quiet with bytes waiting in the socket")
		}
	})
	t.Run("a socket that is never silent", func(t *testing.T) {
		// Something arrives every few milliseconds, as from a hub that pings,
		// and none of it is a close. The reader does not wait for a silence
		// that will not come: once it has been through what the socket held
		// when the window ended, the link is still open.
		near, far := net.Pipe()
		defer near.Close()
		defer far.Close()
		conn := &settleConn{Conn: near}
		quiet := make(chan time.Time, 1)
		until := time.Now().Add(80 * time.Millisecond)
		conn.watch(until, func() { quiet <- time.Now() })
		go func() {
			for {
				if _, err := far.Write([]byte("ping")); err != nil {
					return
				}
				time.Sleep(settleConfirm / 5)
			}
		}()
		go func() {
			buffer := make([]byte, 16)
			for {
				if _, err := conn.Read(buffer); err != nil {
					return
				}
			}
		}()

		select {
		case at := <-quiet:
			if at.Before(until) {
				t.Fatalf("called quiet %s before the window ended", until.Sub(at))
			}
		case <-time.After(2 * time.Second):
			t.Fatal("never called quiet on a socket that stayed open and busy")
		}
	})
	t.Run("a link settled another way reads without deadlines", func(t *testing.T) {
		near, far := net.Pipe()
		defer near.Close()
		defer far.Close()
		conn := &settleConn{Conn: near}
		var called atomic.Bool
		conn.watch(time.Now().Add(40*time.Millisecond), func() { called.Store(true) })
		conn.forget()
		go func() {
			time.Sleep(40*time.Millisecond + 3*settleConfirm)
			_, _ = far.Write([]byte("spoken"))
		}()

		buffer := make([]byte, 16)
		n, err := conn.Read(buffer)

		if err != nil || string(buffer[:n]) != "spoken" || called.Load() {
			t.Fatalf("read %q, %v; quiet called: %v", buffer[:n], err, called.Load())
		}
	})
}

func TestAHubLinkKeepsItsFirstVerdict(t *testing.T) {
	refusal := clientKeyRejected("", Identity{})
	refused := newHubLink()
	refused.end(refusal)
	refused.end(nil) // the caller's close, after the hub's word
	refused.hold()
	if got := refused.refusal(); got != error(refusal) {
		t.Fatalf("the refusal was replaced: %v", got)
	}

	held := newHubLink()
	held.hold()
	held.end(refusal)
	if _, isHeld, err := held.verdict(); !isHeld || err != nil || held.refusal() != nil {
		t.Fatal("a close after the hub's acceptance must not undo it")
	}

	// Running out of time settles nothing.
	pending := newHubLink()
	if pending.wait(context.Background(), 10*time.Millisecond) {
		t.Fatal("a wait that ran out reported a verdict")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if pending.wait(cancelled, time.Minute) {
		t.Fatal("a cancelled wait reported a verdict")
	}
	if settled, _, _ := pending.verdict(); settled {
		t.Fatal("waiting settled the link")
	}

	// No link at all: a transport that cannot tell.
	var none *hubLink
	none.hold()
	none.end(refusal)
	if settled, _, _ := none.verdict(); settled || none.refusal() != nil || none.wait(context.Background(), time.Millisecond) {
		t.Fatal("a missing link must read as undecided")
	}
}
