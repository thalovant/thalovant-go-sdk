package thalovant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

type WSSTransport struct {
	streams   runtimeStreams
	Identity  Identity
	UserAgent string

	// AllowCleartext lets Connect use a ws:// endpoint on a host that is not
	// loopback. The hub access key travels in the URL query, so over ws://
	// anyone on the path reads it: set this only on a network you trust.
	// False, the default, refuses such an endpoint before anything is sent
	// (ErrCleartextRefused).
	// localhost, 127.0.0.0/8 and ::1 take ws:// either way, and wss:// is
	// never affected.
	AllowCleartext bool

	// NoiseStateDir overrides where the persistent static key and the server
	// pin file live. Empty uses the directory of the file the identity was
	// read from (Identity.SourcePath), else the directory holding the SDK
	// config file (NoiseStateDir()).
	NoiseStateDir string

	BusEvents     chan Event
	HiveEvents    chan HiveMessage
	conn          *websocket.Conn
	connected     bool
	handshake     bool
	lastError     error
	closedRefused bool
	// closedKeyRejected is closedRefused right as an XX handshake ended: the
	// hub refusing this client's own static key (ClientKeyRejectedError).
	closedKeyRejected bool
	// heard is whether a frame from the hub decrypted under the current
	// session's keys: a hub that has spoken accepted the credentials, so no
	// close after that is a refusal.
	heard bool
	// finalSent is whether this attempt sent the last message of an XX
	// handshake: the one that shows the hub this client's static key.
	finalSent  bool
	connection connectionTelemetry
	// handshakeAt is when the Noise handshake completed, the start of the
	// window in which a close is still the hub's answer to it.
	handshakeAt time.Time
	// pattern is the Noise pattern the current attempt chose, and forceXX
	// makes the next attempt choose XX whatever is pinned: after a failed KK,
	// only XX tells a changed password from a changed hub key.
	pattern        string
	forceXX        bool
	handshakeReady chan struct{}
	readDone       chan struct{}
	writeMu        contextMutex
	receiveMu      sync.Mutex
	attempt        *wssConnectionAttempt
	mu             sync.RWMutex

	// link is the current connection's standing with the hub, and watch the
	// connection under its reader, which ends the settle window (hub_link.go).
	// Both are replaced with every connection attempt.
	link  *hubLink
	watch *settleConn
	// dial replaces the TCP dial of the next connection; tests set it.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
	// askAfter and askWait replace pingAfter and pingWait; tests set them.
	askAfter, askWait time.Duration

	// generation identifies one connection attempt. Disconnect does not wait
	// for readLoop to exit, so a loop from a previous attempt can still be
	// running when a reconnect begins; everything it writes back is gated on
	// its generation still being current.
	generation uint64

	// v3 Noise state, all guarded by mu
	serverHello    map[string]any
	noiseHandshake *noiseHandshake
	session        *noiseSession
	nodeID         string

	// derivePSK costs 64 MiB and roughly 200ms and its result is fixed for a
	// (password, node id) pair, so a reconnect to the same hub reuses it
	// instead of paying for it again. The password is part of the key: a caller
	// that swaps Identity.Password and reconnects on this same transport would
	// otherwise be handed the previous password's key, which the hub refuses
	// exactly as it refuses a wrong password. It is held in memory only --
	// Identity already carries it there -- and never written beside the key.
	cachedPSK         []byte
	cachedPSKNodeID   string
	cachedPSKPassword string
}

func NewWSSTransport(identity Identity) *WSSTransport {
	return &WSSTransport{
		Identity:       identity,
		UserAgent:      DefaultUserAgent,
		BusEvents:      make(chan Event, 32),
		HiveEvents:     make(chan HiveMessage, 32),
		handshakeReady: make(chan struct{}),
		readDone:       make(chan struct{}),
	}
}

type wssConnectionAttempt struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

type wssGenerationKey struct{}

func (t *WSSTransport) Connect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	t.mu.Lock()
	if t.connected && t.handshake && t.conn != nil {
		t.mu.Unlock()
		return nil
	}
	if pending := t.attempt; pending != nil {
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
		case <-pending.done:
			if ctx.Err() != nil {
				return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
			}
			return pending.err
		}
	}
	owned, cancel := context.WithTimeout(ctx, 20*time.Second)
	pending := &wssConnectionAttempt{done: make(chan struct{}), cancel: cancel}
	t.attempt = pending
	t.forceXX = false
	old := t.beginConnectionLocked()
	generation := t.generation
	t.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	err := t.connectGeneration(owned, generation)
	t.mu.Lock()
	retryXX := err != nil && t.pattern == noisePatternKK && errors.Is(err, ErrHubRefused) && owned.Err() == nil
	if retryXX {
		// A KK attempt the hub refused, or whose answer did not authenticate,
		// is followed at once, inside this connect, by one XX attempt: KK
		// cannot tell a changed password from a changed hub key, and XX can.
		// It is no downgrade -- the pinned key is still checked when XX
		// completes, so a hub that is not the pinned one still fails.
		t.forceXX = true
		old = t.beginConnectionLocked()
		generation = t.generation
	}
	t.mu.Unlock()
	if retryXX {
		if old != nil {
			_ = old.Close()
		}
		err = t.connectGeneration(owned, generation)
	}
	cancel()
	t.mu.Lock()
	pending.err = err
	if t.attempt == pending {
		t.attempt = nil
	}
	close(pending.done)
	t.mu.Unlock()
	return err
}

func (t *WSSTransport) connectGeneration(ctx context.Context, generation uint64) (result error) {
	var conn *websocket.Conn
	defer func() {
		if result != nil {
			t.poisonGeneration(generation, conn, result)
		}
	}()
	endpoint := t.Identity.EndpointFor(ProtocolWSS)
	if endpoint == "" {
		return fmt.Errorf("%w: identity does not include a WSS endpoint", ErrProtocol)
	}
	if t.Identity.Password == "" {
		return fmt.Errorf("%w: the v3 Noise handshake needs the identity password", ErrIdentity)
	}
	endpointURL, err := authorizedWSSURL(endpoint, t.Authorization(), t.AllowCleartext)
	if err != nil {
		return err
	}
	dialer, watched := t.settleDialer()
	if dialsLoopbackInClear(endpointURL) {
		// ws:// to this machine is allowed because the key does not leave it. A
		// proxy from the environment would carry it elsewhere, in clear: Go
		// skips one for "localhost" in lower case only.
		dialer.Proxy = nil
	}
	conn, response, err := dialer.DialContext(ctx, endpointURL, nil)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
		}
		if response != nil && (response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
			return fmt.Errorf("%w: %w (HTTP %d)", ErrConnection, ErrHubRefused, response.StatusCode)
		}
		return fmt.Errorf("%w: %v", ErrConnection, scrubTransportError(err))
	}
	t.mu.Lock()
	if t.generation != generation || ctx.Err() != nil {
		t.mu.Unlock()
		_ = conn.Close()
		return fmt.Errorf("%w: connection retired during dial", ErrConnection)
	}
	t.conn, t.connected = conn, true
	t.watch = watched.Load()
	link := t.link
	t.connection.markOpen(time.Now(), true)
	ready, closed := t.handshakeReady, t.readDone
	t.mu.Unlock()
	over := make(chan struct{})
	go func() {
		defer close(over)
		t.readLoop(context.Background(), conn, generation, link)
	}()
	if watch := watched.Load(); watch != nil {
		go func() {
			if keepAsking(conn, watch.heard, cmp.Or(t.askAfter, pingAfter), cmp.Or(t.askWait, pingWait), over) {
				t.recordReadFailure(generation, errHubSilent)
				_ = conn.Close()
			}
		}()
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
	case <-closed:
		t.mu.RLock()
		cause, refused, keyRejected := t.lastError, t.closedRefused, t.closedKeyRejected
		t.mu.RUnlock()
		switch {
		case keyRejected:
			return clientKeyRejected(t.NoiseStateDir, t.Identity)
		case errors.Is(cause, ErrHubKeyChanged), errors.Is(cause, ErrHubRefused):
			// This SDK's own verdict on the handshake, already worded.
			return cause
		case refused:
			return fmt.Errorf("%w: %w: the hub closed the link during the handshake: %v", ErrConnection, ErrHubRefused, cause)
		}
		return fmt.Errorf("%w: v3 Noise handshake did not complete: %v", ErrConnection, cause)
	case <-ready:
		t.mu.Lock()
		defer t.mu.Unlock()
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
		}
		if t.generation != generation || t.conn != conn || !t.connected || !t.handshake {
			// A close that landed between the end of the handshake and here
			// is read as it would be a moment later.
			if t.generation == generation {
				switch cause := t.lastError; {
				case t.closedKeyRejected:
					return clientKeyRejected(t.NoiseStateDir, t.Identity)
				case errors.Is(cause, ErrHubKeyChanged), errors.Is(cause, ErrHubRefused):
					return cause
				case t.closedRefused:
					return fmt.Errorf("%w: %w: the hub closed the link right after the handshake: %v", ErrConnection, ErrHubRefused, cause)
				}
			}
			return fmt.Errorf("%w: connection retired before authenticated readiness", ErrConnection)
		}
		t.connection.complete(time.Now())
		return nil
	}
}

func (t *WSSTransport) Disconnect(_ context.Context) error {
	t.mu.Lock()
	conn := t.conn
	pending := t.attempt
	t.generation++
	t.conn, t.connected, t.handshake = nil, false, false
	t.session, t.noiseHandshake, t.serverHello, t.nodeID = nil, nil, nil, ""
	t.connection.close()
	// Before the socket goes, so a send waiting on this link wakes as the
	// teardown starts. A refusal already read from the hub stands.
	t.link.end(nil)
	t.mu.Unlock()
	if pending != nil {
		pending.cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	return nil
}

// Retire only the captured socket and generation, never a replacement session.
func (t *WSSTransport) poisonGeneration(generation uint64, conn *websocket.Conn, err error) {
	t.mu.Lock()
	if t.generation == generation && (conn == nil || t.conn == conn) {
		t.connected, t.handshake, t.conn = false, false, nil
		t.session, t.noiseHandshake, t.serverHello, t.nodeID = nil, nil, nil, ""
		t.lastError = err
		t.connection.fail(time.Now(), err)
	}
	t.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (t *WSSTransport) generationCurrentLocked(ctx context.Context) bool {
	generation, scoped := ctx.Value(wssGenerationKey{}).(uint64)
	return !scoped || generation == t.generation && t.connected && t.conn != nil
}

func staleWSSGeneration() error {
	return fmt.Errorf("%w: stale WebSocket connection generation", ErrConnection)
}

func (t *WSSTransport) Healthcheck() TransportHealth {
	t.mu.RLock()
	defer t.mu.RUnlock()
	health := TransportHealth{Connected: t.connected, HandshakeComplete: t.handshake, TransportAlive: t.connected && t.conn != nil, Connection: t.connection.snapshot()}
	if t.lastError != nil {
		health.LastError = t.lastError.Error()
	}
	return health
}

// currentLink is the link of the latest connection, nil before the first.
func (t *WSSTransport) currentLink() *hubLink {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.link
}

func (t *WSSTransport) ConnectionInfo() TransportConnectionInfo {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.connection.snapshot()
}

// RemoteStaticKey is the server's Noise static public key for the current
// session, hex encoded. Empty before the handshake completes.
func (t *WSSTransport) RemoteStaticKey() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.session == nil {
		return ""
	}
	return t.session.remoteStaticKey
}

func (t *WSSTransport) EmitBus(ctx context.Context, eventType string, data Data, eventContext Context) error {
	return t.sendHiveMessage(ctx, HiveMessage{
		MsgType:  "bus",
		Payload:  map[string]any{"type": eventType, "data": data, "context": eventContext},
		Metadata: map[string]any{},
		Route:    []any{},
	}, true)
}

func (t *WSSTransport) Events() <-chan Event {
	return t.BusEvents
}

func (t *WSSTransport) HiveMessages() <-chan HiveMessage {
	return t.HiveEvents
}

func (t *WSSTransport) SendHiveMessage(ctx context.Context, message HiveMessage, encrypt bool) error {
	return t.sendHiveMessage(ctx, message, encrypt)
}

func (t *WSSTransport) Authorization() string {
	return base64.StdEncoding.EncodeToString([]byte(t.UserAgent + ":" + t.Identity.AccessKey))
}

func (t *WSSTransport) IsHandshakeComplete() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.handshake
}

func (t *WSSTransport) readLoop(ctx context.Context, conn *websocket.Conn, generation uint64, link *hubLink) {
	ctx = context.WithValue(ctx, wssGenerationKey{}, generation)
	defer t.signalReadDone(generation)
	// However the reader stops, its link is over. recordReadFailure has
	// already given the verdict when the connection was still the current
	// one; this is for a reader that outlived it.
	defer link.end(fmt.Errorf("%w: the link to the hub closed before the hub was known to hold the session", ErrConnection))
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		_, payload, err := conn.ReadMessage()
		if err != nil {
			t.recordReadFailure(generation, err)
			return
		}
		if err := t.handleRawMessage(ctx, payload); err != nil {
			t.recordReadFailure(generation, err)
			// Every v3 transport failure is fatal for the session: a frame
			// that does not decrypt at the current counter means tampering,
			// replay or reordering, so the socket goes rather than the frame.
			_ = conn.Close()
			return
		}
	}
}

func (t *WSSTransport) handleRawMessage(ctx context.Context, raw []byte) error {
	t.receiveMu.Lock()
	defer t.receiveMu.Unlock()
	t.mu.RLock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.RUnlock()
		return staleWSSGeneration()
	}
	session := t.session
	t.mu.RUnlock()

	if session != nil {
		payload, isJSON, complete, err := session.decryptFrame(raw)
		if err != nil {
			return err
		}
		// Any frame that decrypts counts, a chunk of a larger message and the
		// hub's own encrypted HELLO included.
		t.mu.Lock()
		if t.generationCurrentLocked(ctx) {
			t.heard = true
			// Only a session the hub accepted has these keys on its side.
			t.link.hold()
			if t.watch != nil {
				t.watch.forget()
			}
		}
		t.mu.Unlock()
		if !complete {
			return nil
		}
		if !isJSON {
			decoded, err := DecodeHiveBinaryFrame(payload)
			if err != nil {
				return err
			}
			payload, err = json.Marshal(decoded)
			if err != nil {
				return err
			}
		}
		raw = payload
	}

	decoded, err := decodeJSONNumbers(raw)
	if err != nil {
		return err
	}
	msgType, _ := decoded["msg_type"].(string)
	payload, _ := decoded["payload"].(map[string]any)

	switch msgType {
	case "hello":
		return t.handleHelloGeneration(ctx, payload)
	case "handshake", "shake":
		return t.handleHandshake(ctx, payload)
	}

	if session == nil {
		return fmt.Errorf("%w: application traffic received before Noise negotiation", ErrConnection)
	}
	var message HiveMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return err
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if !t.generationCurrentLocked(ctx) {
		return staleWSSGeneration()
	}
	dispatchNoiseMessage(t.BusEvents, t.HiveEvents, message, &t.streams)
	return nil
}

// handleHelloGeneration records the server's cleartext HELLO. Both its payload
// and the parameter HANDSHAKE payload are bound into the Noise prologue, so it
// has to be kept verbatim rather than read for the node id alone.
func (t *WSSTransport) handleHelloGeneration(ctx context.Context, payload map[string]any) error {
	nodeID, _ := payload["node_id"].(string)
	t.mu.Lock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.Unlock()
		return staleWSSGeneration()
	}
	if t.session == nil && t.serverHello == nil {
		t.serverHello = payload
		t.nodeID = nodeID
	}
	t.mu.Unlock()
	return nil
}

func (t *WSSTransport) handleHandshake(ctx context.Context, payload map[string]any) error {
	noiseParams, ok := payload["noise"].(map[string]any)
	if !ok {
		return fmt.Errorf("%w: this hub did not offer the v3 Noise handshake; the SDK requires a hub running HiveMind-core 5.x or newer", ErrConnection)
	}
	if _, carriesMessage := noiseParams["msg"]; carriesMessage {
		return t.continueNoiseHandshake(ctx, noiseParams)
	}
	return t.startNoiseHandshake(ctx, payload, noiseParams)
}

// startNoiseHandshake selects a pattern and suite, binds the negotiation into
// the prologue, and sends Noise message 1.
func (t *WSSTransport) startNoiseHandshake(ctx context.Context, handshakePayload, noiseParams map[string]any) error {
	t.mu.RLock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.RUnlock()
		return staleWSSGeneration()
	}
	if t.session != nil || t.noiseHandshake != nil {
		t.mu.RUnlock()
		return fmt.Errorf("%w: duplicate Noise negotiation", ErrConnection)
	}
	serverHello, nodeID := t.serverHello, t.nodeID
	t.mu.RUnlock()

	if nodeID == "" {
		return fmt.Errorf("%w: the hub sent its HANDSHAKE parameters before a HELLO carrying node_id", ErrConnection)
	}

	// The first use of the identity file's directory takes the key this
	// identity had in the old default, once the hub it meets is known.
	stateDir, err := resolveNoiseStateDir(t.NoiseStateDir, t.Identity, nodeID)
	if err != nil {
		return err
	}
	pinned, err := LoadNoisePin(stateDir, nodeID)
	if err != nil {
		return err
	}
	t.mu.RLock()
	choosing := pinned
	if t.forceXX {
		// The pin still decides the outcome: pinServerKey checks it when XX
		// completes.
		choosing = ""
	}
	t.mu.RUnlock()
	pattern, suite, ok := selectNoiseOptions(
		stringSlice(noiseParams["patterns"]),
		stringSlice(noiseParams["suites"]),
		choosing,
	)
	if !ok {
		return fmt.Errorf("%w: no Noise pattern and suite this SDK supports are on offer from the hub", ErrConnection)
	}

	protocolName := noiseProtocolName(pattern, suite)
	prologue, err := buildPrologue(serverHello, handshakePayload, protocolName)
	if err != nil {
		return err
	}
	staticKey, err := LoadOrCreateNoiseKey(stateDir)
	if err != nil {
		return err
	}
	psk, err := t.pskForGeneration(ctx, nodeID)
	if err != nil {
		return err
	}
	handshake, err := newNoiseHandshake(pattern, suite, psk, prologue, staticKey, pinned)
	if err != nil {
		return err
	}

	// Message 1 carries this node's binarize capability and preference-ordered
	// encodings, canonicalized so both peers hash identical bytes.
	noisePayload, err := canonicalJSON(map[string]any{
		"binarize":  false,
		"encodings": []any{},
	})
	if err != nil {
		return err
	}
	message, err := handshake.writeMessage(noisePayload)
	if err != nil {
		return err
	}

	t.mu.Lock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.Unlock()
		return staleWSSGeneration()
	}
	t.noiseHandshake = handshake
	t.pattern = pattern
	t.mu.Unlock()

	return t.sendCleartext(ctx, HiveMessage{
		MsgType: "shake",
		Payload: map[string]any{"noise": map[string]any{
			"pattern": pattern,
			"suite":   suite,
			"msg":     hex.EncodeToString(message),
		}},
		Metadata: map[string]any{},
		Route:    []any{},
	})
}

// continueNoiseHandshake consumes the server's Noise message, sends the final
// message when the pattern needs one, and brings the transport up.
func (t *WSSTransport) continueNoiseHandshake(ctx context.Context, noiseParams map[string]any) error {
	t.mu.RLock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.RUnlock()
		return staleWSSGeneration()
	}
	handshake, nodeID := t.noiseHandshake, t.nodeID
	t.mu.RUnlock()
	if handshake == nil {
		return fmt.Errorf("%w: the hub sent a Noise handshake message before its parameters", ErrConnection)
	}

	encoded, _ := noiseParams["msg"].(string)
	message, err := hex.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("%w: malformed Noise handshake envelope", ErrConnection)
	}

	if _, err := handshake.readMessage(message); err != nil {
		// Authentication failure must not erase trust. Only an explicit
		// ForgetNoisePin after verifying a key rotation may permit a new key.
		// The PSK is the other thing this message authenticates, so a rejection
		// may mean the stored key was derived from a password that has since
		// been rotated. Drop it; the next attempt derives from the current one.
		t.mu.RLock()
		current := t.generationCurrentLocked(ctx)
		t.mu.RUnlock()
		if current {
			t.forgetPSK(nodeID)
		}
		// A message that does not authenticate under the key this password
		// derives is the hub refusing the credentials: a wrong password.
		return fmt.Errorf("%w: %w: the hub's handshake answer did not authenticate under this connection's password: %v", ErrConnection, ErrHubRefused, err)
	}
	if !handshake.complete {
		// XXpsk2 message 3: our encrypted static key and the final DH mix.
		// pattern and suite are named only on message 1.
		final, err := handshake.writeMessage(nil)
		if err != nil {
			return err
		}
		// Marked before it goes out: the hub may read it and close before
		// the write returns.
		t.mu.Lock()
		if t.generationCurrentLocked(ctx) {
			t.finalSent = true
		}
		t.mu.Unlock()
		if err := t.sendCleartext(ctx, HiveMessage{
			MsgType:  "shake",
			Payload:  map[string]any{"noise": map[string]any{"msg": hex.EncodeToString(final)}},
			Metadata: map[string]any{},
			Route:    []any{},
		}); err != nil {
			return err
		}
	}

	session, err := newNoiseSession(handshake)
	if err != nil {
		return err
	}

	t.mu.RLock()
	current := t.generationCurrentLocked(ctx)
	t.mu.RUnlock()
	if !current {
		return staleWSSGeneration()
	}
	if err := t.pinServerKey(nodeID, session.remoteStaticKey); err != nil {
		return err
	}

	t.mu.Lock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.Unlock()
		return staleWSSGeneration()
	}
	t.session = session
	t.noiseHandshake = nil
	t.mu.Unlock()

	// The first Noise transport message is the encrypted HELLO.
	if err := t.sendHiveMessage(ctx, helloHiveMessage(t.Identity, "thalovant-go-wss-"), false); err != nil {
		return err
	}

	t.mu.Lock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.Unlock()
		return staleWSSGeneration()
	}
	if !t.handshake {
		t.handshake = true
		t.handshakeAt = time.Now()
		t.openSettleWindowLocked()
		close(t.handshakeReady)
	}
	t.mu.Unlock()
	return nil
}

// openSettleWindowLocked starts the wait for the hub's word on the handshake
// that just ended; t.mu is held, on the reading goroutine.
//
// After KK there is nothing to wait for: the hub could only write the answer
// this client just read with the client's pinned key and the shared secret.
// After XX the hub has yet to read this client's key, and says nothing when
// it accepts it: the link counts once the reader finds it still open and
// silent DefaultHubSettle from now, or as soon as the hub sends a frame.
func (t *WSSTransport) openSettleWindowLocked() {
	link := t.link
	if t.pattern != noisePatternXX || t.heard {
		link.hold()
		return
	}
	until := t.handshakeAt.Add(DefaultHubSettle)
	if t.watch != nil {
		t.watch.watch(until, link.hold)
		return
	}
	// No connection of this transport's under the reader to ask. Every dial
	// goes through settleDialer, so this is not expected; a timer is the most
	// that can be done, and it does nothing on a link that has ended.
	time.AfterFunc(time.Until(until)+settleConfirm, link.hold)
}

// settleDialer is the dialer for one connection: gorilla's default one, with
// the connection it dials wrapped in a settleConn, which is left in the
// returned pointer.
func (t *WSSTransport) settleDialer() (*websocket.Dialer, *atomic.Pointer[settleConn]) {
	dialer := *websocket.DefaultDialer
	watched := &atomic.Pointer[settleConn]{}
	wrap := func(dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			heard := &heardConn{Conn: conn, last: time.Now()}
			settling := &settleConn{Conn: heard, heard: heard}
			watched.Store(settling)
			return settling, nil
		}
	}
	plain := dialer.NetDialContext
	switch {
	case t.dial != nil:
		plain = t.dial
	case plain != nil:
	case dialer.NetDial != nil:
		legacy := dialer.NetDial
		plain = func(_ context.Context, network, address string) (net.Conn, error) { return legacy(network, address) }
	default:
		plain = (&net.Dialer{}).DialContext
	}
	dialer.NetDialContext = wrap(plain)
	if dialer.NetDialTLSContext != nil {
		dialer.NetDialTLSContext = wrap(dialer.NetDialTLSContext)
	}
	return &dialer, watched
}

// pinServerKey enforces trust on first use: the first key seen for a node id is
// recorded, and a later key that does not match it is refused.
//
// A changed key means either the hub was reinstalled or another machine is
// answering at this address. The SDK cannot tell those apart, so it refuses and
// leaves clearing the pin (ForgetNoisePin) as a deliberate act.
func (t *WSSTransport) pinServerKey(nodeID, remoteStaticKey string) error {
	return pinNoisePeer(t.stateDir(), nodeID, remoteStaticKey)
}

// stateDir is where this transport keeps its key and hub pins; see
// NoiseStateDir.
func (t *WSSTransport) stateDir() string {
	dir, _ := noiseStateDirFor(t.NoiseStateDir, t.Identity)
	return dir
}

// pskFor derives (or reuses) the pre-shared key for a hub.
func (t *WSSTransport) pskFor(nodeID string) []byte {
	psk, _ := t.pskForGeneration(context.Background(), nodeID)
	return psk
}

func (t *WSSTransport) pskForGeneration(ctx context.Context, nodeID string) ([]byte, error) {
	password := t.Identity.Password

	t.mu.Lock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.Unlock()
		return nil, staleWSSGeneration()
	}
	cached, sameHub := t.cachedPSK, t.cachedPSKNodeID == nodeID
	samePassword := t.cachedPSKPassword == password
	t.mu.Unlock()
	stateDir := t.stateDir()

	if cached != nil && sameHub && samePassword {
		return cached, nil
	}

	// Having already derived for this hub under a different password means the
	// stored key belongs to that one, so the disk read would only return
	// something known to be stale.
	psk := []byte(nil)
	if !(cached != nil && sameHub) {
		// On disk before deriving: the answer never changes for a password and
		// hub, so a restart should not pay argon2id again. A key left from a
		// password rotated elsewhere is caught by the handshake, which
		// forgets it.
		psk = LoadCachedPSK(stateDir, nodeID)
	}
	if psk == nil {
		psk = derivePSK(password, nodeID)
		t.mu.RLock()
		current := t.generationCurrentLocked(ctx)
		t.mu.RUnlock()
		if !current {
			return nil, staleWSSGeneration()
		}
		// Persisting is an optimisation, never a reason to fail the connection.
		_ = SaveCachedPSK(stateDir, nodeID, psk)
	}

	t.mu.Lock()
	if !t.generationCurrentLocked(ctx) {
		t.mu.Unlock()
		return nil, staleWSSGeneration()
	}
	t.cachedPSK, t.cachedPSKNodeID, t.cachedPSKPassword = psk, nodeID, password
	t.mu.Unlock()
	return psk, nil
}

// forgetPSK drops the cached key for a hub, in memory and on disk. The
// handshake calls it when the hub rejects the key we offered.
func (t *WSSTransport) forgetPSK(nodeID string) {
	t.mu.Lock()
	if t.cachedPSKNodeID == nodeID {
		t.cachedPSK, t.cachedPSKNodeID, t.cachedPSKPassword = nil, "", ""
	}
	t.mu.Unlock()
	_ = ForgetCachedPSK(t.stateDir(), nodeID)
}

// sendCleartext writes a handshake message as a JSON text frame. Only the
// handshake exchange itself travels this way; everything after Split() goes
// through the Noise session.
func (t *WSSTransport) sendCleartext(ctx context.Context, message HiveMessage) error {
	t.mu.RLock()
	generation, conn := t.generation, t.conn
	current := t.generationCurrentLocked(ctx)
	t.mu.RUnlock()
	if !current {
		return staleWSSGeneration()
	}
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return t.writeGeneration(ctx, generation, conn, nil, func() error { return conn.WriteMessage(websocket.TextMessage, raw) })
}

func (t *WSSTransport) sendHiveMessage(ctx context.Context, message HiveMessage, _ bool) error {
	t.mu.RLock()
	generation, session, conn, link := t.generation, t.session, t.conn, t.link
	current := t.generationCurrentLocked(ctx)
	_, scoped := ctx.Value(wssGenerationKey{}).(uint64)
	authenticated := t.handshake || scoped && message.MsgType == "hello"
	t.mu.RUnlock()
	if scoped {
		// The reader's own HELLO: nobody waits on it, least of all the reader.
		link = nil
	}
	// Taken with the connection this frame is written to, and before the
	// write: the hub's refusal can be read, and the caller can close the
	// client, before the send looks again.
	noteSentLink(ctx, link)
	if !current {
		return notSent(staleWSSGeneration())
	}
	if session == nil || !authenticated {
		return notSent(fmt.Errorf("%w: refusing to send before the v3 Noise session is established", ErrConnection))
	}
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return t.writeGeneration(ctx, generation, conn, link, func() error {
		return session.sendMessage(raw, true, func(frame []byte) error { return conn.WriteMessage(websocket.BinaryMessage, frame) })
	})
}

// wssWriteTimeout bounds the physical write of one frame once it has started.
const wssWriteTimeout = 20 * time.Second

// Cancellation while queued never advances a cipher. After admission, failed or
// cancelled writes poison only this captured generation, because delivery is uncertain.
//
// link is the link an application frame goes out on, nil for the handshake's
// own frames. A write to it that fails says the link is gone, not why, and
// its reader may hold the hub's close: the reader gets closeCodeGrace to end
// the session with the hub's verdict before the socket is taken from it.
func (t *WSSTransport) writeGeneration(ctx context.Context, generation uint64, conn *websocket.Conn, link *hubLink, write func() error) error {
	if conn == nil {
		return notSent(fmt.Errorf("%w: HiveMind WSS transport is not connected", ErrConnection))
	}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := lockToSend(bounded, &t.writeMu); err != nil {
		// Still queued behind another frame: nothing of this one was
		// encrypted or written, so the Noise stream is intact.
		return err
	}
	t.mu.RLock()
	current := t.generation == generation && t.conn == conn && t.connected
	t.mu.RUnlock()
	if !current {
		t.writeMu.Unlock()
		return notSent(staleWSSGeneration())
	}
	if err := questionSendOf(ctx).begin(); err != nil {
		t.writeMu.Unlock()
		return err
	}
	// Held: the frame is written to the end whatever becomes of the caller,
	// bounded by the physical send timeout alone -- half of one would break
	// the Noise stream. Only the wait above may be withdrawn; a caller that
	// leaves now gets errFinishing, and the link is kept.
	return finishWithout(ctx, func() error {
		physical, stopPhysical := context.WithTimeout(context.Background(), wssWriteTimeout)
		defer stopPhysical()
		deadline, _ := physical.Deadline()
		_ = conn.SetWriteDeadline(deadline)
		finished := make(chan struct{})
		stop := context.AfterFunc(physical, func() { _ = conn.Close(); close(finished) })
		err := write()
		if !stop() {
			<-finished
		}
		_ = conn.SetWriteDeadline(time.Time{})
		if physical.Err() != nil {
			err = fmt.Errorf("%w: %w", ErrTimeout, physical.Err())
		} else if timeoutErr, ok := err.(net.Error); ok && timeoutErr.Timeout() {
			err = fmt.Errorf("%w: %w", ErrTimeout, err)
		}
		return err
	}, func(err error) {
		if err != nil {
			link.wait(context.Background(), closeCodeGrace)
			t.poisonGeneration(generation, conn, err)
		}
		t.writeMu.Unlock()
	})
}

// decodeJSONNumbers decodes a JSON object keeping numbers as their original
// literal text, so a payload re-serialized for the prologue matches the bytes
// the server hashed.
func decodeJSONNumbers(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoded := map[string]any{}
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

func stringSlice(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// authorizedWSSURL is the URL Connect dials: the endpoint with the access key
// in its query, where the hub reads it. Over ws:// that query is readable on
// the path, so ws:// is refused for any host but a loopback one unless
// allowCleartext is set. The refusal (ErrCleartextRefused) names the host and
// nothing else of the URL: never the key, the query or the userinfo.
func authorizedWSSURL(endpoint string, authorization string, allowCleartext bool) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "ws" && parsed.Scheme != "wss" {
		return "", fmt.Errorf("%w: WSS endpoint must start with ws:// or wss://", ErrConnection)
	}
	if parsed.Scheme == "ws" && !allowCleartext && !isLoopbackHost(parsed.Hostname()) {
		host := parsed.Hostname()
		if host == "" {
			host = "an endpoint with no host"
		}
		return "", fmt.Errorf("%w to %s: the access key would travel unencrypted; use wss://, or set AllowCleartext if you trust this network", ErrCleartextRefused, host)
	}
	query := parsed.Query()
	query.Set("authorization", authorization)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// isLoopbackHost reports a literal loopback host: localhost in any case, an
// IPv4 address in 127.0.0.0/8, or ::1. Nothing is resolved, so any other name
// counts as remote even when it points at this machine. So does an IPv4
// address written as IPv6 (::ffff:127.0.0.1), as in the other SDKs.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	// netip and not net.ParseIP, which reads ::ffff:127.0.0.1 as 127.0.0.1.
	address, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	if address.Is4() {
		return address.IsLoopback()
	}
	return address == netip.IPv6Loopback()
}

// dialsLoopbackInClear reports a ws:// URL to this machine.
func dialsLoopbackInClear(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	return err == nil && parsed.Scheme == "ws" && isLoopbackHost(parsed.Hostname())
}

func helloHiveMessage(identity Identity, prefix string) HiveMessage {
	return HiveMessage{
		MsgType: "hello",
		Payload: map[string]any{
			"pubkey":  identity.PublicKey,
			"session": map[string]any{"session_id": prefix + NewSessionID()},
			"site_id": identity.SiteID,
		},
		Metadata: map[string]any{},
		Route:    []any{},
	}
}

func (t *WSSTransport) beginConnection() {
	t.mu.Lock()
	old := t.beginConnectionLocked()
	t.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

func (t *WSSTransport) beginConnectionLocked() *websocket.Conn {
	old := t.conn
	t.conn = nil
	t.generation++
	// The connection this one replaces is over, on this side if the hub had
	// not ended it; its verdict stays with whoever still holds its link.
	t.link.end(nil)
	t.link, t.watch = newHubLink(), nil
	t.lastError = nil
	t.closedRefused = false
	t.closedKeyRejected = false
	t.heard = false
	t.finalSent = false
	t.handshakeAt = time.Time{}
	t.pattern = ""
	t.connected = false
	t.handshake = false
	t.session = nil
	t.noiseHandshake = nil
	t.serverHello = nil
	t.nodeID = ""
	t.handshakeReady = make(chan struct{})
	t.readDone = make(chan struct{})
	t.connection.begin(time.Now())
	return old
}

// recordReadFailure stores why the read loop stopped, but only while its
// connection is still the current one. A loop left over from a previous attempt
// would otherwise overwrite lastError and mark a fresh connection failed.
func (t *WSSTransport) recordReadFailure(generation uint64, err error) {
	// Worded before the lock is taken: naming the key folders reads the disk.
	keyRejection := clientKeyRejected(t.NoiseStateDir, t.Identity)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.generation != generation || !t.connected {
		return
	}
	t.lastError = err
	var closed *websocket.CloseError
	code := 0
	if errors.As(err, &closed) {
		code = closed.Code
	}
	// The close's own time decides: gorilla learns the code with the close,
	// so it is never late here. The reader ends the settle window itself, by
	// finding the socket silent after it; while it has not, this close was in
	// the socket first, however late the reader came to it.
	sinceHandshake := time.Since(t.handshakeAt)
	if settled, _, _ := t.link.verdict(); !settled && sinceHandshake > DefaultHubSettle {
		sinceHandshake = DefaultHubSettle
	}
	t.closedRefused = errors.Is(err, ErrHubRefused) ||
		closeRefuses(code, !t.handshake, sinceHandshake, 0, t.heard)
	// A refusal once this client has sent the last message of an XX
	// handshake, with nothing from the hub since: the hub read this client's
	// static key and refused it (it pinned another one for the connection).
	t.closedKeyRejected = t.closedRefused && t.pattern == noisePatternXX && t.finalSent && !t.heard &&
		!errors.Is(err, ErrHubRefused)
	// The verdict goes to the link with the pattern and the frames of the
	// connection it ended: the next dial resets them. It is given under the
	// same lock that marks the transport down, so a send that finds no
	// connection finds the reason with it.
	t.link.end(t.endedLocked(err, keyRejection))
	t.connected = false
	t.handshake = false
	t.session = nil
	t.noiseHandshake = nil
	t.connection.fail(time.Now(), err)
}

// endedLocked is what the end of the current connection means to a send or a
// health check that waits on its link: the hub's refusal, worded as Connect
// words it, or a drop. recordReadFailure has classified cause; t.mu is held.
func (t *WSSTransport) endedLocked(cause error, keyRejection *ClientKeyRejectedError) error {
	switch {
	case t.closedKeyRejected:
		return keyRejection
	case errors.Is(cause, ErrHubKeyChanged), errors.Is(cause, ErrHubRefused):
		// This SDK's own verdict on the handshake, already worded.
		return cause
	case t.closedRefused:
		return fmt.Errorf("%w: %w: the hub closed the link right after the handshake: it does not accept these credentials, or not yet", ErrConnection, ErrHubRefused)
	}
	return fmt.Errorf("%w: the link to the hub closed before the hub was known to hold the session: %v", ErrConnection, cause)
}

// refusalCloseCodes are how a hub closes a socket whose credentials it
// refuses: no status (1005) for an access key it does not know and after a
// Noise abort, 1008 for a malformed authorization, and 1000. Anything else --
// 1001, 1011, 1013, a socket that ended with no close frame (1006) -- is the
// hub's trouble or the network's, not a verdict on the credentials.
var refusalCloseCodes = map[int]bool{
	websocket.CloseNormalClosure:    true,
	websocket.CloseNoStatusReceived: true,
	websocket.ClosePolicyViolation:  true,
}

// closeCodeGrace is how late a transport may learn a close's code and still
// have it count (URLSession reports that a socket closed before how).
const closeCodeGrace = 250 * time.Millisecond

// closeRefuses reports whether a close is the hub refusing the credentials
// rather than a drop (link-keeping-vectors.json). code is the RFC 6455 close
// code, 0 when the socket ended with no close frame. A refusal code counts
// during the handshake -- any step of it -- or within DefaultHubSettle after
// it, by the close's own time (afterHandshake), when the code was learnt no
// more than closeCodeGrace after the close (codeLate), and only while the hub
// has sent nothing that decrypted under the session's keys
// (afterAuthenticatedFrame): a hub refuses a key before it sends anything, so
// one that has spoken accepted it, and its close is a drop.
func closeRefuses(code int, duringHandshake bool, afterHandshake, codeLate time.Duration, afterAuthenticatedFrame bool) bool {
	if afterAuthenticatedFrame || !refusalCloseCodes[code] || codeLate > closeCodeGrace {
		return false
	}
	return duringHandshake || afterHandshake <= DefaultHubSettle
}

// ClosedRefused reports whether the hub refused this connection's credentials
// the last time it ended: a handshake message that did not authenticate (a
// wrong password), or a close with no status, 1000, 1005 or 1008 during the
// handshake or within DefaultHubSettle after it. A hub that does not know a
// client's static key says so only by closing then; the same codes later are a
// hub going away, which is a drop. A new connection attempt clears it.
func (t *WSSTransport) ClosedRefused() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.closedRefused
}

// keyRejection is a *ClientKeyRejectedError when the last close refused this
// client's own key, and nil otherwise.
func (t *WSSTransport) keyRejection() error {
	t.mu.RLock()
	rejected, explicit := t.closedKeyRejected, t.NoiseStateDir
	t.mu.RUnlock()
	if !rejected {
		return nil
	}
	return clientKeyRejected(explicit, t.Identity)
}

// signalReadDone unblocks a Connect still waiting on the handshake once the
// read loop has stopped, so a refused connection reports its cause instead of
// running out the clock.
//
// Disconnect does not wait for readLoop to exit, so a loop from a previous
// attempt can outlive it. Closing the current readDone from that loop would
// abort the new handshake, so it only fires for its own generation.
func (t *WSSTransport) signalReadDone(generation uint64) {
	t.mu.Lock()
	if t.generation != generation {
		t.mu.Unlock()
		return
	}
	done := t.readDone
	t.readDone = nil
	t.mu.Unlock()
	if done != nil {
		close(done)
	}
}

func (t *WSSTransport) completeConnection() {
	t.mu.Lock()
	t.connection.complete(time.Now())
	t.mu.Unlock()
}

func (t *WSSTransport) failConnection(err error) {
	t.mu.Lock()
	t.lastError = err
	t.connection.fail(time.Now(), err)
	t.mu.Unlock()
}
