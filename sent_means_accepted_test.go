package thalovant

// A send that returns means the hub holds the session.
//
// After an XX handshake a hub accepts this client's key by saying nothing and
// refuses it by closing. These tests run every fire-and-forget send, and the
// health check, against a loopback hub that refuses the way a real network
// shows it: it completes the handshake, reads the client's next frames
// without answering, and only then closes. A hub that closes at once proves
// nothing: on loopback its close arrives before the client writes, the write
// fails, and the test passes on code that has the hole.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// hubPlan is what a settleHub does once a handshake has completed.
type hubPlan struct {
	// answers makes it send each application frame back, as a hub that acts
	// on one does; speaksFirst makes it send one frame as the handshake ends.
	answers     bool
	speaksFirst bool
	// closes makes it close the connection after reading `after` frames from
	// the client without answering (the encrypted HELLO is the first), and
	// then waiting `wait`.
	closes bool
	after  int
	wait   time.Duration
	// code is the close code; 0 is a close frame with no status, which a
	// client reads as 1005. cut ends the socket with no close frame instead.
	code int
	cut  bool
	// onNudge makes it hold the close until the test calls nudge; pings makes
	// it send a WebSocket ping then, before it waits and closes.
	onNudge bool
	pings   bool
	// chatter makes it send a WebSocket ping this often from the end of the
	// handshake on, and nothing else.
	chatter time.Duration
	// mute makes it answer no ping.
	mute bool
}

// settleHub is a loopback hub over WSS with real Noise. It always completes
// the handshake; what it does next is its plan.
type settleHub struct {
	server   *httptest.Server
	identity Identity
	sockets  sync.WaitGroup

	mu           sync.Mutex
	plan         hubPlan
	peer         []byte
	failUpgrades int
	nudges       chan struct{}
	connections  int
	patterns     []string
	// pinged is how many pings of the client it read.
	pinged int
	// frames is every application frame the hub read before it closed, and
	// late counts the ones that arrived after it had sent its close.
	frames []HiveMessage
	late   int
}

var (
	settleHubPSKOnce sync.Once
	settleHubPSK     []byte
)

func newSettleHub(t *testing.T, plan hubPlan) *settleHub {
	t.Helper()
	settleHubPSKOnce.Do(func() { settleHubPSK = derivePSK("test-password", "test-hub") })
	hub := &settleHub{plan: plan, nudges: make(chan struct{}, 1)}
	key := newHubKey(t)
	hub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.serve(w, r, &transportResponder{key: key, psk: settleHubPSK})
	}))
	endpoint := "ws" + strings.TrimPrefix(hub.server.URL, "http")
	hub.identity = Identity{AccessKey: "test-access", Password: "test-password", SiteID: "test-site", DefaultMaster: endpoint}
	hub.identity.DataPlaneEndpoints = HubDataPlaneEndpoints{WSS: endpoint}
	t.Cleanup(func() {
		hub.server.CloseClientConnections()
		hub.server.Close()
		hub.sockets.Wait()
	})
	return hub
}

func (h *settleHub) serve(w http.ResponseWriter, r *http.Request, responder *transportResponder) {
	h.mu.Lock()
	plan := h.plan
	refuseUpgrade := h.failUpgrades > 0
	if refuseUpgrade {
		h.failUpgrades--
	}
	// A hub offers KK to a client whose key it has pinned.
	responder.peer = append([]byte(nil), h.peer...)
	h.mu.Unlock()
	if refuseUpgrade {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	h.sockets.Add(1)
	defer h.sockets.Done()
	defer conn.Close()
	pong := conn.PingHandler()
	conn.SetPingHandler(func(data string) error {
		h.mu.Lock()
		h.pinged++
		h.mu.Unlock()
		if plan.mute {
			return nil
		}
		return pong(data)
	})
	h.mu.Lock()
	h.connections++
	h.mu.Unlock()
	responder.reset()
	flush := func() error {
		for _, raw := range responder.plain {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
				return err
			}
		}
		responder.plain = nil
		return nil
	}
	say := func(payload []byte) error {
		return responder.session.sendMessage(payload, true, func(frame []byte) error {
			return conn.WriteMessage(websocket.BinaryMessage, frame)
		})
	}
	if flush() != nil {
		return
	}
	read := 0
	for {
		if responder.session != nil && plan.closes && read >= plan.after {
			if plan.onNudge {
				select {
				case <-h.nudges:
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Second):
					return
				}
				if plan.pings && conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(2*time.Second)) != nil {
					return
				}
			}
			time.Sleep(plan.wait)
			h.close(conn, plan)
			return
		}
		kind, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if responder.session == nil {
			if responder.receive(raw, kind == websocket.BinaryMessage) != nil {
				closeLikeAHub(conn)
				return
			}
			if flush() != nil {
				return
			}
			if responder.session != nil {
				h.mu.Lock()
				h.peer = append([]byte(nil), responder.peer...)
				h.patterns = append(h.patterns, responder.patterns...)
				h.mu.Unlock()
				if plan.chatter > 0 {
					h.sockets.Add(1)
					go func() {
						defer h.sockets.Done()
						for conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) == nil {
							time.Sleep(plan.chatter)
						}
					}()
				}
				if plan.speaksFirst {
					ready, _ := json.Marshal(HiveMessage{MsgType: "bus", Payload: map[string]any{"type": "hub.ready", "data": map[string]any{}, "context": map[string]any{}}, Metadata: map[string]any{}, Route: []any{}})
					if say(ready) != nil {
						return
					}
				}
			}
			continue
		}
		read++
		payload, _, complete, err := responder.session.decryptFrame(raw)
		if err != nil {
			return
		}
		if !complete {
			continue
		}
		var message HiveMessage
		if json.Unmarshal(payload, &message) != nil {
			return
		}
		if message.MsgType == "hello" {
			continue
		}
		h.mu.Lock()
		h.frames = append(h.frames, message)
		h.mu.Unlock()
		if plan.answers && say(payload) != nil {
			return
		}
	}
}

// close ends the connection the way the plan says, and counts what the client
// still sends after the close.
func (h *settleHub) close(conn *websocket.Conn, plan hubPlan) {
	if plan.cut {
		_ = conn.UnderlyingConn().Close()
		return
	}
	message := []byte{}
	if plan.code != 0 {
		message = websocket.FormatCloseMessage(plan.code, "")
	}
	if conn.WriteMessage(websocket.CloseMessage, message) != nil {
		return
	}
	// As closeLikeAHub: finish the closing handshake before the socket goes.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		h.mu.Lock()
		h.late++
		h.mu.Unlock()
	}
}

// nudge lets a hub whose plan waits for it go on to its close.
func (h *settleHub) nudge() { h.nudges <- struct{}{} }

// received is how many application frames reached the hub, before and after
// its close.
func (h *settleHub) received() (before, late int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.frames), h.late
}

func (h *settleHub) lastPattern() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.patterns) == 0 {
		return ""
	}
	return h.patterns[len(h.patterns)-1]
}

// client is a WSS client of this hub keeping its key in stateDir. A fresh
// folder meets the hub with XX.
func (h *settleHub) client(t *testing.T, stateDir string) *Client {
	t.Helper()
	transport := NewWSSTransport(h.identity)
	transport.NoiseStateDir = stateDir
	client := &Client{Identity: h.identity, Transport: transport, ConnectTimeout: 20 * time.Second}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	return client
}

func (h *settleHub) connected(t *testing.T, stateDir string) *Client {
	t.Helper()
	client := h.client(t, stateDir)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	return client
}

// sessionOver is a HubSession that holds client.
func sessionOver(t *testing.T, client *Client) *HubSession {
	t.Helper()
	session, err := NewHubSession(func(ctx context.Context) (HubSessionClient, error) {
		if err := client.Connect(ctx); err != nil {
			return nil, err
		}
		return client, nil
	}, DefaultHubSessionPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	return session
}

// fireAndForgetSends is every public call that writes one frame and waits for
// no answer.
var fireAndForgetSends = []struct {
	name string
	send func(t *testing.T, ctx context.Context, client *Client) error
}{
	{"Emit", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Emit(ctx, "skill.note", Data{"note": "le thé est prêt"}, nil)
	}},
	{"Reply", func(_ *testing.T, ctx context.Context, c *Client) error {
		asked := Event{Name: "skill.question", Context: Context{"source": "skill", "destination": "client"}}
		return c.Reply(ctx, asked, "skill.answer", Data{"answer": "oui"}, nil)
	}},
	{"SendUtterance", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.SendUtterance(ctx, "allume la lumière du salon", RequestOptions{})
	}},
	{"SendAction", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.SendAction(ctx, "ouvrir le garage", ActionOptions{Title: "Ouvrir"})
	}},
	{"SendCode", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.SendCode(ctx, "482913", CodeOptions{})
	}},
	{"Conversation.SendUtterance", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Conversation(ConversationOptions{}).SendUtterance(ctx, "et dans la cuisine", RequestOptions{})
	}},
	{"Conversation.SendAction", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Conversation(ConversationOptions{}).SendAction(ctx, "fermer le garage", ActionOptions{})
	}},
	{"Conversation.SendCode", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Conversation(ConversationOptions{}).SendCode(ctx, "007", CodeOptions{})
	}},
	{"Propagate", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Propagate(ctx, "mesh.note", Data{"note": "partout"}, nil)
	}},
	{"Escalate", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Escalate(ctx, "mesh.note", Data{"note": "plus haut"}, nil)
	}},
	{"Broadcast", func(_ *testing.T, ctx context.Context, c *Client) error {
		return c.Broadcast(ctx, "mesh.note", Data{"note": "à tous"}, nil)
	}},
	{"HubSession.Emit", func(t *testing.T, ctx context.Context, c *Client) error {
		return sessionOver(t, c).Emit(ctx, "skill.note", Data{"note": "par la session"}, nil)
	}},
	{"HubSession.Reply", func(t *testing.T, ctx context.Context, c *Client) error {
		asked := Event{Name: "skill.question", Context: Context{"source": "skill", "destination": "client"}}
		return sessionOver(t, c).Reply(ctx, asked, "skill.answer", Data{"answer": "non"}, nil)
	}},
}

// refusalCloses are the two ways a hub closes on a client key it will not
// take: a policy violation, and a close frame with no status.
var refusalCloses = []struct {
	name string
	code int
}{
	{"1008", websocket.ClosePolicyViolation},
	{"no status", 0},
}

// assertKeyRejected checks err is the hub refusing this client's key, naming
// the folder the key is in.
func assertKeyRejected(t *testing.T, err error, stateDir string) {
	t.Helper()
	if err == nil {
		t.Fatal("reported as sent on a link the hub refused")
	}
	var rejected *ClientKeyRejectedError
	if !errors.As(err, &rejected) || !errors.Is(err, ErrClientKeyRejected) || !errors.Is(err, ErrHubRefused) || !errors.Is(err, ErrConnection) {
		t.Fatalf("want the hub's refusal of this client's key, got %T: %v", err, err)
	}
	if !sameDirectory(rejected.KeyFolder, stateDir) {
		t.Fatalf("the refusal names key folder %q, the key is in %q", rejected.KeyFolder, stateDir)
	}
}

func TestASendOnALinkTheHubRefusesIsNotReportedSent(t *testing.T) {
	for _, send := range fireAndForgetSends {
		for _, closing := range refusalCloses {
			t.Run(send.name+"/"+closing.name, func(t *testing.T) {
				// The hub reads the HELLO and the frame, answers neither, closes.
				hub := newSettleHub(t, hubPlan{closes: true, after: 2, code: closing.code})
				stateDir := t.TempDir()
				client := hub.connected(t, stateDir)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				err := send.send(t, ctx, client)

				assertKeyRejected(t, err, stateDir)
				if before, late := hub.received(); before != 1 || late != 0 {
					t.Fatalf("the frame must be written once: the hub read %d before its close and %d after", before, late)
				}
			})
		}
	}
}

// waitForLinkEnded waits until the transport has read the hub's close.
func waitForLinkEnded(t *testing.T, client *Client) {
	t.Helper()
	waitFor(t, func() bool { return client.ConnectionInfo().Phase == ConnectionError })
}

func TestASendAfterTheHubClosedSaysWhyTheLinkStopped(t *testing.T) {
	for _, closing := range refusalCloses {
		t.Run(closing.name, func(t *testing.T) {
			// Here the close wins the race: nothing is written at all.
			hub := newSettleHub(t, hubPlan{closes: true, after: 1, wait: 200 * time.Millisecond, code: closing.code})
			stateDir := t.TempDir()
			client := hub.connected(t, stateDir)
			waitForLinkEnded(t, client)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			err := client.Emit(ctx, "skill.note", Data{}, nil)

			assertKeyRejected(t, err, stateDir)
			if before, late := hub.received(); before != 0 || late != 0 {
				t.Fatalf("nothing should have been written: the hub read %d and %d", before, late)
			}
		})
	}
}

func TestACloseThatIsNoRefusalIsAConnectionError(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan hubPlan
	}{
		{"1011", hubPlan{closes: true, after: 2, code: websocket.CloseInternalServerErr}},
		{"no close frame", hubPlan{closes: true, after: 2, cut: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newSettleHub(t, tc.plan)
			client := hub.connected(t, t.TempDir())
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			err := client.Emit(ctx, "skill.note", Data{}, nil)

			if err == nil {
				t.Fatal("reported as sent on a link that dropped before the hub's word")
			}
			if !errors.Is(err, ErrConnection) || errors.Is(err, ErrHubRefused) {
				t.Fatalf("a drop is a connection error and no refusal, got %T: %v", err, err)
			}
		})
	}
}

func TestTheFirstSendOnASilentLinkReturnsWhenTheWindowEnds(t *testing.T) {
	// A hub that accepts says nothing: the frame is there, and the send
	// returns once the link has stayed open for the settle window.
	hub := newSettleHub(t, hubPlan{})
	client := hub.connected(t, t.TempDir())
	connected := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := client.Emit(ctx, "skill.note", Data{"n": 1}, nil); err != nil {
		t.Fatalf("first send: %v", err)
	}
	waited := time.Since(connected)
	if waited < DefaultHubSettle-150*time.Millisecond || waited > DefaultHubSettle+3*time.Second {
		t.Fatalf("the first send returned %s after the connect; the window is %s", waited, DefaultHubSettle)
	}
	waitFor(t, func() bool { before, _ := hub.received(); return before == 1 })

	// The link is proven: the next send does not wait.
	again := time.Now()
	if err := client.Emit(ctx, "skill.note", Data{"n": 2}, nil); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if took := time.Since(again); took > 500*time.Millisecond {
		t.Fatalf("a send on a proven link waited %s", took)
	}
	waitFor(t, func() bool { before, _ := hub.received(); return before == 2 })
}

func TestAHubThatPingsNeitherProvesTheLinkNorKeepsTheSendWaiting(t *testing.T) {
	// A ping is not the hub's word: nothing in it is written with the
	// session's keys, so the send still waits for the window to end. And a
	// socket that is never silent must not keep it waiting past that.
	hub := newSettleHub(t, hubPlan{chatter: 5 * time.Millisecond})
	client := hub.connected(t, t.TempDir())
	connected := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := client.Emit(ctx, "skill.note", Data{"note": "le thé est prêt"}, nil)

	waited := time.Since(connected)
	if err != nil {
		t.Fatalf("the hub kept the link, and the send failed after %s: %v", waited, err)
	}
	if waited < DefaultHubSettle-150*time.Millisecond || waited > DefaultHubSettle+2*time.Second {
		t.Fatalf("the send returned %s after the connect; the window is %s", waited, DefaultHubSettle)
	}
}

func TestASendOnALinkAlreadyProvenDoesNotWait(t *testing.T) {
	send := func(t *testing.T, client *Client) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		started := time.Now()
		if err := client.Emit(ctx, "skill.note", Data{}, nil); err != nil {
			t.Fatalf("send: %v", err)
		}
		if took := time.Since(started); took > 500*time.Millisecond {
			t.Fatalf("the send waited %s on a link the hub had already proven", took)
		}
	}
	t.Run("the hub has spoken", func(t *testing.T) {
		hub := newSettleHub(t, hubPlan{speaksFirst: true})
		send(t, hub.connected(t, t.TempDir()))
	})
	t.Run("the hub answers the frame", func(t *testing.T) {
		hub := newSettleHub(t, hubPlan{answers: true})
		send(t, hub.connected(t, t.TempDir()))
	})
	t.Run("paired, KK", func(t *testing.T) {
		hub := newSettleHub(t, hubPlan{})
		stateDir := t.TempDir()
		// First contact pins both ways; the second handshake is KK.
		first := hub.connected(t, stateDir)
		if err := first.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		second := hub.connected(t, stateDir)
		if pattern := hub.lastPattern(); pattern != noisePatternKK {
			t.Fatalf("the second handshake was %s, want KK", pattern)
		}
		send(t, second)
	})
}

func TestClosingTheClientDuringTheWaitEndsTheSendWithoutAnError(t *testing.T) {
	hub := newSettleHub(t, hubPlan{})
	client := hub.connected(t, t.TempDir())
	started := time.Now()
	sent := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sent <- client.Emit(ctx, "skill.note", Data{}, nil)
	}()
	waitFor(t, func() bool { before, _ := hub.received(); return before == 1 })

	if err := client.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("the caller closed the client with nothing heard from the hub: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send outlived the client")
	}
	if took := time.Since(started); took > DefaultHubSettle-100*time.Millisecond {
		t.Fatalf("the send took %s: it waited out the window instead of ending with the close", took)
	}
}

func TestATeardownDuringTheWaitIsAConnectionError(t *testing.T) {
	// The link is taken down by something other than the caller's own Close
	// (another call's cleanup): the frame was written, the hub's word never
	// came, and nobody asked for this send to end.
	hub := newSettleHub(t, hubPlan{})
	client := hub.connected(t, t.TempDir())
	started := time.Now()
	sent := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sent <- client.Emit(ctx, "skill.note", Data{}, nil)
	}()
	waitFor(t, func() bool { before, _ := hub.received(); return before == 1 })

	if err := client.Transport.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-sent:
		if !errors.Is(err, ErrConnection) || errors.Is(err, ErrHubRefused) {
			t.Fatalf("want a connection error, got %T: %v", err, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send did not end with the teardown")
	}
	if took := time.Since(started); took > DefaultHubSettle-100*time.Millisecond {
		t.Fatalf("the send took %s: it waited out the window instead of ending with the teardown", took)
	}
}

func TestAWaitCutShortIsNotTheHubsAcceptance(t *testing.T) {
	// The caller's deadline ends the wait before the window does. The frame
	// was written and the link is still up, but running out of time is not
	// the hub's word.
	hub := newSettleHub(t, hubPlan{})
	client := hub.connected(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	err := client.Emit(ctx, "skill.note", Data{}, nil)

	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want a timeout, got %T: %v", err, err)
	}
	waitFor(t, func() bool { before, _ := hub.received(); return before == 1 })
	// The link was not torn down for it, and a later send is confirmed.
	later, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := client.Emit(later, "skill.note", Data{}, nil); err != nil {
		t.Fatalf("the next send: %v", err)
	}
	if before, late := hub.received(); before != 2 || late != 0 {
		t.Fatalf("the hub read %d frames and %d late, want 2 and 0", before, late)
	}
}

func TestAFailedDialThenARefusedLinkStillRaisesTheRefusal(t *testing.T) {
	hub := newSettleHub(t, hubPlan{closes: true, after: 2, code: websocket.ClosePolicyViolation})
	hub.failUpgrades = 1
	stateDir := t.TempDir()
	client := hub.client(t, stateDir)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Propagate dials for itself. The first dial does not get as far as a
	// handshake, and must not leave anything a later send reads as its own.
	if err := client.Propagate(ctx, "mesh.note", Data{}, nil); err == nil || errors.Is(err, ErrHubRefused) {
		t.Fatalf("the first dial failed before any handshake: %v", err)
	}
	err := client.Propagate(ctx, "mesh.note", Data{}, nil)

	assertKeyRejected(t, err, stateDir)
}

// healthy is how a caller reads a health: up, and through the handshake.
func healthy(health TransportHealth) bool {
	return health.Connected && health.HandshakeComplete
}

func TestHealthcheckDoesNotCallARefusedLinkHealthy(t *testing.T) {
	for _, closing := range refusalCloses {
		t.Run("the hub closes 200 ms after the HELLO/"+closing.name, func(t *testing.T) {
			// A health check sends nothing after the HELLO, so the hub waits
			// before it closes: the check runs while the link still looks up.
			hub := newSettleHub(t, hubPlan{closes: true, after: 1, wait: 200 * time.Millisecond, code: closing.code})
			stateDir := t.TempDir()
			client := hub.connected(t, stateDir)

			health := client.Healthcheck()

			if healthy(health) {
				t.Fatalf("a link the hub refused read as healthy: %+v", health)
			}
			if !strings.Contains(health.LastError, ErrClientKeyRejected.Error()) || !strings.Contains(health.LastError, stateDir) {
				t.Fatalf("the reason must be the refusal, naming the key folder: %q", health.LastError)
			}
		})
		t.Run("the hub closes as the handshake ends/"+closing.name, func(t *testing.T) {
			hub := newSettleHub(t, hubPlan{closes: true, code: closing.code})
			stateDir := t.TempDir()
			client := hub.client(t, stateDir)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := client.Connect(ctx); err != nil {
				// The close can land before the connect has returned.
				assertKeyRejected(t, err, stateDir)
				return
			}

			health := client.Healthcheck()

			if healthy(health) {
				t.Fatalf("a link the hub refused read as healthy: %+v", health)
			}
			if !strings.Contains(health.LastError, ErrClientKeyRejected.Error()) {
				t.Fatalf("the reason must be the refusal: %q", health.LastError)
			}
		})
	}
}

func TestHealthcheckOnAnAcceptedLinkIsUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan hubPlan
	}{
		{"the hub has spoken", hubPlan{speaksFirst: true}},
		{"the hub stays silent", hubPlan{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newSettleHub(t, tc.plan)
			client := hub.connected(t, t.TempDir())

			health := client.Healthcheck()

			if !healthy(health) || !health.TransportAlive || health.LastError != "" || health.Connection.Phase != ConnectionReady {
				t.Fatalf("an accepted link must read as before: %+v", health)
			}
		})
	}
}
