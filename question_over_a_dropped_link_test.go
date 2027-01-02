package thalovant

// A question asked while the link to the hub is gone for a moment. The hub
// here is a real local WebSocket server that can go away and come back on the
// same address with the same key.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type droppingHub struct {
	t          *testing.T
	address    string
	shared     *transportResponder
	identity   Identity
	stateDir   string
	mu         sync.Mutex
	server     *httptest.Server
	conns      []*websocket.Conn
	questions  int
	silent     bool
	sockets    sync.WaitGroup
	cutOnHeard bool
}

func newDroppingHub(t *testing.T) *droppingHub {
	t.Helper()
	hub := &droppingHub{t: t, shared: newTransportResponder(t), stateDir: t.TempDir()}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hub.address = listener.Addr().String()
	hub.serve(listener)
	url := "ws://" + hub.address
	hub.identity = Identity{AccessKey: "test-access", Password: "test-password", SiteID: "test-site", DefaultMaster: url}
	hub.identity.DataPlaneEndpoints = HubDataPlaneEndpoints{WSS: url}
	t.Cleanup(func() {
		hub.goAway()
		hub.sockets.Wait()
	})
	return hub
}

func (h *droppingHub) serve(listener net.Listener) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(h.handle))
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	h.mu.Lock()
	h.server = server
	h.mu.Unlock()
}

func (h *droppingHub) goAway() {
	h.mu.Lock()
	server, conns := h.server, h.conns
	h.server, h.conns = nil, nil
	h.mu.Unlock()
	if server != nil {
		_ = server.Listener.Close()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
	if server != nil {
		server.Close()
	}
}

func (h *droppingHub) comeBack() {
	for attempt := 0; ; attempt++ {
		listener, err := net.Listen("tcp", h.address)
		if err == nil {
			h.serve(listener)
			return
		}
		if attempt > 40 {
			h.t.Errorf("the hub could not come back: %v", err)
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (h *droppingHub) heard() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.questions
}

func (h *droppingHub) handle(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	h.sockets.Add(1)
	defer h.sockets.Done()
	defer conn.Close()
	h.mu.Lock()
	h.conns = append(h.conns, conn)
	h.mu.Unlock()
	responder := &transportResponder{key: h.shared.key, psk: h.shared.psk}
	responder.reset()
	flush := func() error {
		for _, raw := range responder.plain {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
				return err
			}
		}
		responder.plain = nil
		for _, raw := range responder.binary {
			payload, _ := base64.StdEncoding.DecodeString(raw)
			if err := conn.WriteMessage(websocket.BinaryMessage, payload); err != nil {
				return err
			}
		}
		responder.binary = nil
		return nil
	}
	if flush() != nil {
		return
	}
	for {
		kind, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if kind != websocket.BinaryMessage || responder.session == nil {
			if responder.receive(raw, kind == websocket.BinaryMessage) != nil || flush() != nil {
				return
			}
			continue
		}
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
		bus := message.Payload
		if message.MsgType != "bus" || bus["type"] != EventRecognizerLoopUtterance {
			continue
		}
		h.mu.Lock()
		h.questions++
		silent := h.silent
		h.mu.Unlock()
		if silent {
			return
		}
		for _, reply := range []map[string]any{
			{"type": EventSpeak, "data": map[string]any{"utterance": "done"}, "context": bus["context"]},
			{"type": EventUtteranceHandled, "data": map[string]any{}, "context": bus["context"]},
		} {
			frame := []byte(marshalHive("bus", reply))
			if responder.session.sendMessage(frame, true, func(chunk []byte) error {
				return conn.WriteMessage(websocket.BinaryMessage, chunk)
			}) != nil {
				return
			}
		}
	}
}

func (h *droppingHub) client() *Client {
	transport := NewWSSTransport(h.identity)
	transport.NoiseStateDir = h.stateDir
	return &Client{Identity: h.identity, Transport: transport, ConnectTimeout: 3 * time.Second}
}

func connectedToDroppingHub(t *testing.T) (*droppingHub, *Client) {
	t.Helper()
	hub := newDroppingHub(t)
	client := hub.client()
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	return hub, client
}

func waitForLinkDown(t *testing.T, client *Client) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for client.Healthcheck().Connected {
		if time.Now().After(deadline) {
			t.Fatal("the client never noticed the hub going away")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var quickAsk = askWithin(15 * time.Second)

func askWithin(timeout time.Duration) AskOptions {
	return AskOptions{RequestOptions: RequestOptions{Timeout: timeout}, ReplySettle: 50 * time.Millisecond}
}

func TestQuestionWaitsForALinkThatComesBack(t *testing.T) {
	hub, client := connectedToDroppingHub(t)
	hub.goAway()
	waitForLinkDown(t, client)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		time.Sleep(1500 * time.Millisecond)
		hub.comeBack()
	}()
	reply, err := client.AskWithOptions(context.Background(), "turn on the lamp", quickAsk)
	<-returned
	if err != nil || reply.Text != "done" {
		t.Fatalf("ask = %q, %v", reply.Text, err)
	}
	if hub.heard() != 1 {
		t.Fatalf("the hub heard the question %d times", hub.heard())
	}
}

// dyingTransport loses its link between the readiness check and the write.
type dyingTransport struct {
	*WSSTransport
	once sync.Once
	die  func()
}

func (d *dyingTransport) EmitBus(ctx context.Context, eventType string, data Data, eventContext Context) error {
	if eventType == EventRecognizerLoopUtterance {
		d.once.Do(d.die)
	}
	return d.WSSTransport.EmitBus(ctx, eventType, data, eventContext)
}

func TestQuestionIsSentWhenTheLinkDiesBeforeItsFirstByte(t *testing.T) {
	hub := newDroppingHub(t)
	wss := NewWSSTransport(hub.identity)
	wss.NoiseStateDir = hub.stateDir
	transport := &dyingTransport{WSSTransport: wss}
	transport.die = func() { _ = wss.Disconnect(context.Background()) }
	client := &Client{Identity: hub.identity, Transport: transport, ConnectTimeout: 3 * time.Second}
	defer client.Close(context.Background())
	reply, err := client.AskWithOptions(context.Background(), "turn on the lamp", quickAsk)
	if err != nil || reply.Text != "done" {
		t.Fatalf("ask = %q, %v", reply.Text, err)
	}
	if hub.heard() != 1 {
		t.Fatalf("the hub heard the question %d times", hub.heard())
	}
}

func TestQuestionThatArrivedIsNotSentAgain(t *testing.T) {
	hub, client := connectedToDroppingHub(t)
	hub.mu.Lock()
	hub.silent = true
	hub.mu.Unlock()
	_, err := client.AskWithOptions(context.Background(), "set a timer", askWithin(3*time.Second))
	if err == nil {
		t.Fatal("a question cut before its answer succeeded")
	}
	time.Sleep(500 * time.Millisecond)
	if hub.heard() != 1 {
		t.Fatalf("the hub heard the question %d times", hub.heard())
	}
}

func TestQuestionGivesUpWhenTheLinkStaysAway(t *testing.T) {
	hub, client := connectedToDroppingHub(t)
	hub.goAway()
	waitForLinkDown(t, client)
	began := time.Now()
	_, err := client.AskWithOptions(context.Background(), "turn on the lamp", quickAsk)
	took := time.Since(began)
	if err == nil {
		t.Fatal("a question to a hub that stayed away succeeded")
	}
	if took < 3*time.Second || took > 9*time.Second {
		t.Fatalf("gave up after %v, want a bounded wait of about 6 s", took)
	}
	// Nothing is queued for later.
	hub.comeBack()
	time.Sleep(500 * time.Millisecond)
	if hub.heard() != 0 {
		t.Fatal("a question that had failed was sent later")
	}
	// A whole window ran out: the next one does not wait again.
	hub.goAway()
	began = time.Now()
	if _, err = client.AskWithOptions(context.Background(), "again", quickAsk); err == nil || time.Since(began) > 2*time.Second {
		t.Fatalf("the question after a spent window took %v (%v)", time.Since(began), err)
	}
}

func TestQuestionToAHubNeverReachedFailsAtOnce(t *testing.T) {
	hub := newDroppingHub(t)
	hub.goAway()
	client := hub.client()
	began := time.Now()
	_, err := client.AskWithOptions(context.Background(), "hello", quickAsk)
	if err == nil || time.Since(began) > 2*time.Second {
		t.Fatalf("took %v (%v)", time.Since(began), err)
	}
}

func TestQuestionWaitEndsWithTheCallersTimeout(t *testing.T) {
	hub, client := connectedToDroppingHub(t)
	hub.goAway()
	waitForLinkDown(t, client)
	began := time.Now()
	_, err := client.AskWithOptions(context.Background(), "hello", askWithin(1200*time.Millisecond))
	if err == nil || time.Since(began) > 2500*time.Millisecond {
		t.Fatalf("took %v (%v)", time.Since(began), err)
	}
}

func TestCloseAndCancelEndTheQuestionsWait(t *testing.T) {
	for _, how := range []string{"close", "cancel"} {
		t.Run(how, func(t *testing.T) {
			hub, client := connectedToDroppingHub(t)
			hub.goAway()
			waitForLinkDown(t, client)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				time.Sleep(time.Second)
				if how == "close" {
					_ = client.Close(context.Background())
				} else {
					cancel()
				}
			}()
			began := time.Now()
			_, err := client.AskWithOptions(ctx, "hello", quickAsk)
			if err == nil || time.Since(began) > 3500*time.Millisecond {
				t.Fatalf("took %v (%v)", time.Since(began), err)
			}
		})
	}
}

func TestSessionQuestionWaitsForALinkThatComesBack(t *testing.T) {
	hub := newDroppingHub(t)
	session, err := NewHubSession(func(ctx context.Context) (HubSessionClient, error) {
		client := hub.client()
		if err := client.Connect(ctx); err != nil {
			_ = client.Close(context.Background())
			return nil, err
		}
		return client, nil
	}, DefaultHubSessionPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if _, err := session.Ask(context.Background(), "first", quickAsk); err != nil {
		t.Fatal(err)
	}
	hub.goAway()
	time.Sleep(300 * time.Millisecond)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		time.Sleep(1500 * time.Millisecond)
		hub.comeBack()
	}()
	reply, err := session.Ask(context.Background(), "second", quickAsk)
	<-returned
	if err != nil || reply.Text != "done" {
		t.Fatalf("ask = %q, %v", reply.Text, err)
	}
	if hub.heard() != 2 {
		t.Fatalf("the hub heard %d questions, want 2", hub.heard())
	}
}

func TestQuestionIsNotWaitedForOnARefusal(t *testing.T) {
	for _, err := range []error{ErrCleartextRefused, ErrHubRefused, ErrClientKeyRejected, ErrHubKeyChanged, context.Canceled} {
		if questionWorthWaitingFor(errors.Join(ErrConnection, err)) && !errors.Is(err, context.Canceled) {
			t.Errorf("%v would be waited for", err)
		}
	}
	if !questionWorthWaitingFor(ErrConnection) || !questionWorthWaitingFor(ErrTimeout) || questionWorthWaitingFor(errors.New(strings.Repeat("x", 3))) {
		t.Error("connection and timeout errors are waited for, others are not")
	}
}
