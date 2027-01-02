package thalovant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

type TransportHealth struct {
	Connected         bool
	HandshakeComplete bool
	TransportAlive    bool
	LastError         string
	Connection        TransportConnectionInfo
}

type TransportConnectionPhase string

const (
	ConnectionIdle       TransportConnectionPhase = "idle"
	ConnectionConnecting TransportConnectionPhase = "connecting"
	ConnectionHandshake  TransportConnectionPhase = "handshake"
	ConnectionReady      TransportConnectionPhase = "ready"
	ConnectionClosed     TransportConnectionPhase = "closed"
	ConnectionError      TransportConnectionPhase = "error"
)

type TransportConnectionInfo struct {
	Phase           TransportConnectionPhase `json:"phase"`
	StartedAt       time.Time                `json:"started_at,omitempty"`
	ConnectedAt     time.Time                `json:"connected_at,omitempty"`
	TransportOpenMS float64                  `json:"transport_open_ms,omitempty"`
	SocketOpenMS    float64                  `json:"socket_open_ms,omitempty"`
	HandshakeMS     float64                  `json:"handshake_ms,omitempty"`
	ConnectMS       float64                  `json:"connect_ms,omitempty"`
	LastError       string                   `json:"last_error,omitempty"`
}

type HiveMessage struct {
	MsgType string         `json:"msg_type"`
	Payload map[string]any `json:"payload"`
	// Binary is set only on a BINARY frame, whose payload is bytes, not JSON.
	Binary       *ThalovantBinary `json:"-"`
	Metadata     map[string]any   `json:"metadata"`
	Route        []any            `json:"route"`
	Node         any              `json:"node"`
	TargetSiteID any              `json:"target_site_id"`
	TargetPubKey any              `json:"target_pubkey"`
	SourcePeer   any              `json:"source_peer"`
}

type RuntimeTransport interface {
	Connect(ctx context.Context) error
	Disconnect(ctx context.Context) error
	Healthcheck() TransportHealth
	ConnectionInfo() TransportConnectionInfo
	EmitBus(ctx context.Context, eventType string, data Data, eventContext Context) error
	Events() <-chan Event
}

type HTTPTransport struct {
	streams      runtimeStreams
	Identity     Identity
	UserAgent    string
	PollInterval time.Duration
	HTTPClient   *http.Client
	// NoiseStateDir selects the persistent client key and hub pin directory.
	// Empty uses the directory of the file the identity was read from
	// (Identity.SourcePath), else NoiseStateDir().
	NoiseStateDir string
	noise         *noiseChannel
	pollMu        contextMutex
	lifecycleMu   contextMutex
	pollDone      chan struct{}
	BusEvents     chan Event
	HiveEvents    chan HiveMessage
	admitted      bool
	connected     bool
	handshake     bool
	lastError     error
	// closedRefused and closedKeyRejected are the hub's verdict on the last
	// session: see ClosedRefused.
	closedRefused     bool
	closedKeyRejected bool
	connection        connectionTelemetry
	cancelPolling     context.CancelFunc
	mu                sync.RWMutex
}

func NewHTTPTransport(identity Identity) *HTTPTransport {
	return &HTTPTransport{
		Identity:     identity,
		UserAgent:    DefaultUserAgent,
		PollInterval: time.Second,
		HTTPClient:   http.DefaultClient,
		BusEvents:    make(chan Event, 32),
		HiveEvents:   make(chan HiveMessage, 32),
	}
}

func (t *HTTPTransport) BaseURL() string {
	return t.Identity.EndpointBase()
}

// requireTLSEndpoint refuses a hub endpoint that is not https.
func requireTLSEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("%w: the HTTP transport needs a valid https:// endpoint; got %q", ErrConnection, endpoint)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("%w: refusing to use the HTTP transport over %s://. It needs an https:// endpoint: without TLS every message and the access key travel in the clear", ErrConnection, parsed.Scheme)
	}
	return nil
}

func (t *HTTPTransport) Authorization() string {
	return base64.StdEncoding.EncodeToString([]byte(t.UserAgent + ":" + t.Identity.AccessKey))
}

// Connect opens the HTTP session and completes the v3 Noise handshake. A KK
// handshake the hub refuses, or whose answer does not authenticate, is
// followed at once by one XX handshake inside this connect, since only XX
// tells a changed password (ErrHubRefused) from a changed hub key
// (ErrHubKeyChanged); the XX attempt's outcome is the connect's.
//
// A request answered 401 or 403 while this client sends the last frames of
// an XX handshake it completed is the hub refusing this client's own key: a
// *ClientKeyRejectedError.
func (t *HTTPTransport) Connect(ctx context.Context) error {
	// A verdict left by the last session is not this call's: an attempt that
	// fails before it begins a session (a lock wait, the cleanup of the old
	// admission) must not come back as that session's key rejection.
	t.mu.Lock()
	t.closedRefused, t.closedKeyRejected = false, false
	t.mu.Unlock()
	channel, err := t.connectAttempt(ctx, false)
	if retryKKWithXX(ctx, channel, err) {
		_, err = t.connectAttempt(ctx, true)
	}
	if err != nil {
		if rejected := t.keyRejection(); rejected != nil {
			return rejected
		}
	}
	return err
}

// ClosedRefused reports whether the hub refused this connection's
// credentials the last time it ended: a request answered 401 or 403 before
// the hub had sent anything that decrypted under the session's keys. A hub
// that has spoken accepted the credentials, so a refusal after that is not
// read as one. A new connection attempt clears it.
func (t *HTTPTransport) ClosedRefused() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.closedRefused
}

// keyRejection is a *ClientKeyRejectedError when the last session ended with
// the hub refusing this client's own key, and nil otherwise.
func (t *HTTPTransport) keyRejection() error {
	t.mu.RLock()
	rejected, explicit := t.closedKeyRejected, t.NoiseStateDir
	t.mu.RUnlock()
	if !rejected {
		return nil
	}
	return clientKeyRejected(explicit, t.Identity)
}

// connectAttempt is one connect: a fresh session and one handshake, with XX
// forced when forceXX is set. It returns the Noise channel it used, if it got
// as far as making one.
func (t *HTTPTransport) connectAttempt(ctx context.Context, forceXX bool) (channel *noiseChannel, err error) {
	ctx, cancelConnect := context.WithTimeout(ctx, 20*time.Second)
	defer cancelConnect()
	if err := t.lifecycleMu.Lock(ctx); err != nil {
		return channel, fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	defer t.lifecycleMu.Unlock()
	// Join any manually driven poll before deciding this session is reusable.
	if err := t.pollMu.Lock(ctx); err != nil {
		return channel, fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	health := t.Healthcheck()
	t.pollMu.Unlock()
	if health.Connected && health.HandshakeComplete {
		return channel, nil
	}
	if err := t.stopPolling(ctx); err != nil {
		return channel, err
	}
	if err := t.pollMu.Lock(ctx); err != nil {
		return channel, fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	defer t.pollMu.Unlock()
	t.mu.Lock()
	admitted := t.admitted
	t.mu.Unlock()
	if admitted {
		// The HTTP plugin only offers a fresh handshake for an unregistered peer.
		// Reset this object's own previous admission before renewing its session.
		cleanupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, cleanupErr := t.request(cleanupCtx, http.MethodPost, "/disconnect", nil)
		cancel()
		if cleanupErr != nil {
			t.failConnection(cleanupErr)
			return channel, cleanupErr
		}
		t.mu.Lock()
		t.admitted = false
		t.mu.Unlock()
	}
	t.invalidateNoise()
	t.beginConnection()
	defer func() {
		if err != nil {
			t.failConnection(err)
		}
	}()
	if err = requireTLSEndpoint(t.BaseURL()); err != nil {
		return channel, err
	}
	if t.Identity.Password == "" {
		return channel, fmt.Errorf("%w: v3 Noise requires the identity password", ErrIdentity)
	}
	client := t.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	// Never mutate the caller's client or a process-global default. Keep the jar
	// across requests and reconnects for the HTTP plugin's replica affinity cookie.
	copyClient := *client
	// Identity authorization and encrypted form traffic are bound to this
	// endpoint; never let a redirect move credentials or downgrade TLS.
	copyClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	if copyClient.Jar == nil {
		copyClient.Jar, err = cookiejar.New(nil)
		if err != nil {
			return channel, err
		}
	}
	t.HTTPClient = &copyClient
	channel = &noiseChannel{identity: t.Identity, stateDir: t.NoiseStateDir, write: t.writeFrame, forceXX: forceXX}
	t.mu.Lock()
	t.noise = channel
	t.mu.Unlock()
	handshakeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err = t.request(handshakeCtx, http.MethodPost, "/connect", nil); err != nil {
		return channel, err
	}
	t.mu.Lock()
	t.connected = true
	t.admitted = true
	t.connection.markOpen(time.Now(), false)
	t.mu.Unlock()
	defer func() {
		if err != nil {
			cleanupCtx, cleanupCancel := context.WithTimeout(ctx, 2*time.Second)
			defer cleanupCancel()
			_, cleanupErr := t.request(cleanupCtx, http.MethodPost, "/disconnect", nil)
			if cleanupErr == nil {
				t.mu.Lock()
				t.admitted = false
				t.mu.Unlock()
			}
		}
	}()
	for !t.IsHandshakeComplete() {
		if err = t.pollOnceLocked(handshakeCtx); err != nil {
			return channel, err
		}
		if t.IsHandshakeComplete() {
			break
		}
		select {
		case <-handshakeCtx.Done():
			return channel, fmt.Errorf("%w: HiveMind HTTP Noise handshake timed out", ErrTimeout)
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.completeConnection()
	pollCtx, pollCancel := context.WithCancel(context.Background())
	t.cancelPolling = pollCancel
	t.pollDone = make(chan struct{})
	go func(done chan struct{}) { defer close(done); t.pollLoop(pollCtx) }(t.pollDone)
	return channel, nil
}

// stopPolling joins the old reader before replacing a channel, preventing a
// previous connection's delayed poll from consuming a new session's counters.
func (t *HTTPTransport) stopPolling(ctx context.Context) error {
	if t.cancelPolling != nil {
		t.cancelPolling()
		t.cancelPolling = nil
	}
	if t.pollDone != nil {
		select {
		case <-t.pollDone:
			t.pollDone = nil
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
		}
	}
	return nil
}

// Disconnect bounds the caller while retaining teardown ownership until old
// readers retire. Only an acknowledged remote reset clears admission.
func (t *HTTPTransport) Disconnect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := t.lifecycleMu.Lock(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	t.mu.Lock()
	t.connected, t.handshake = false, false
	t.connection.close()
	t.mu.Unlock()
	result := make(chan error, 1)
	go func() {
		defer t.lifecycleMu.Unlock()
		// The caller may leave, but a replacement connection must not race a
		// stale poll. A custom HTTP client that ignores cancellation keeps this
		// worker's ownership until its actual operation returns.
		_ = t.stopPolling(context.Background())
		_ = t.pollMu.Lock(context.Background())
		defer t.pollMu.Unlock()
		t.invalidateNoise()
		t.mu.RLock()
		admitted := t.admitted
		t.mu.RUnlock()
		var err error
		if admitted {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err = t.request(cleanupCtx, http.MethodPost, "/disconnect", nil)
			cleanupCancel()
		}
		t.mu.Lock()
		t.connected, t.handshake = false, false
		if err == nil {
			t.admitted = false
		}
		t.noise = nil
		t.connection.close()
		t.mu.Unlock()
		result <- err
	}()
	select {
	case err := <-result:
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
		}
		return err
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
	}
}

func (t *HTTPTransport) invalidateNoise() {
	t.mu.Lock()
	channel := t.noise
	t.noise = nil
	t.connected, t.handshake = false, false
	t.mu.Unlock()
	if channel != nil {
		channel.mu.Lock()
		channel.failed = true
		channel.mu.Unlock()
	}
}

// RemoteStaticKey returns the authenticated peer key, empty outside a session.
func (t *HTTPTransport) RemoteStaticKey() string {
	t.mu.RLock()
	channel := t.noise
	t.mu.RUnlock()
	if channel == nil {
		return ""
	}
	return channel.remoteKey()
}

func (t *HTTPTransport) Healthcheck() TransportHealth {
	t.mu.RLock()
	defer t.mu.RUnlock()
	health := TransportHealth{Connected: t.connected, HandshakeComplete: t.handshake, TransportAlive: t.connected, Connection: t.connection.snapshot()}
	if t.lastError != nil {
		health.LastError = t.lastError.Error()
	}
	return health
}

func (t *HTTPTransport) ConnectionInfo() TransportConnectionInfo {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.connection.snapshot()
}

func (t *HTTPTransport) EmitBus(ctx context.Context, eventType string, data Data, eventContext Context) error {
	return t.sendHiveMessage(ctx, HiveMessage{
		MsgType:  "bus",
		Payload:  map[string]any{"type": eventType, "data": data, "context": eventContext},
		Metadata: map[string]any{},
		Route:    []any{},
	}, true)
}

func (t *HTTPTransport) Events() <-chan Event {
	return t.BusEvents
}

func (t *HTTPTransport) HiveMessages() <-chan HiveMessage {
	return t.HiveEvents
}

func (t *HTTPTransport) SendHiveMessage(ctx context.Context, message HiveMessage, encrypt bool) error {
	return t.sendHiveMessage(ctx, message, encrypt)
}

func (t *HTTPTransport) IsHandshakeComplete() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.handshake
}

func (t *HTTPTransport) pollLoop(ctx context.Context) {
	ticker := time.NewTicker(t.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := t.PollOnce(ctx); err != nil {
				channel, refused, rejected := t.readVerdict(err)
				t.mu.Lock()
				if channel != nil && t.noise == channel {
					t.closedRefused, t.closedKeyRejected = refused, rejected
				}
				t.lastError = err
				t.handshake = false
				t.noise = nil
				t.connected = false
				t.connection.fail(time.Now(), err)
				t.mu.Unlock()
				return
			}
		}
	}
}

func (t *HTTPTransport) PollOnce(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := t.pollMu.Lock(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	defer t.pollMu.Unlock()
	return t.pollOnceLocked(ctx)
}

func (t *HTTPTransport) pollOnceLocked(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			t.failConnection(err)
		}
	}()
	body, err := t.request(ctx, http.MethodGet, "/get_messages", nil)
	if err != nil {
		return err
	}
	messages, ok := body["messages"].([]any)
	if !ok {
		return fmt.Errorf("%w: malformed HTTP message queue", ErrProtocol)
	}
	for _, raw := range messages {
		if err := t.handleRawMessage(ctx, raw); err != nil {
			return err
		}
	}
	t.mu.RLock()
	channel := t.noise
	t.mu.RUnlock()
	if channel == nil || !channel.ready() {
		return nil
	}
	body, err = t.request(ctx, http.MethodGet, "/get_binary_messages", nil)
	if err != nil {
		return err
	}
	frames, ok := body["b64_messages"].([]any)
	if !ok {
		return fmt.Errorf("%w: malformed HTTP binary message queue", ErrProtocol)
	}
	for _, encoded := range frames {
		value, ok := encoded.(string)
		if !ok {
			return fmt.Errorf("%w: malformed HTTP binary frame", ErrProtocol)
		}
		raw, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return fmt.Errorf("%w: malformed HTTP binary frame", ErrProtocol)
		}
		message, err := channel.receive(ctx, raw, true)
		if err != nil {
			return err
		}
		t.dispatch(message)
	}
	return nil
}

func (t *HTTPTransport) handleRawMessage(ctx context.Context, raw any) error {
	var rawBytes []byte
	if value, ok := raw.(string); ok {
		rawBytes = []byte(value)
	} else {
		var err error
		rawBytes, err = json.Marshal(raw)
		if err != nil {
			return err
		}
	}
	t.mu.RLock()
	channel := t.noise
	t.mu.RUnlock()
	if channel == nil {
		return fmt.Errorf("%w: HTTP transport is not connected", ErrConnection)
	}
	message, err := channel.receive(ctx, rawBytes, false)
	if err != nil {
		return err
	}
	t.dispatch(message)
	if channel.ready() {
		t.mu.Lock()
		t.handshake = true
		t.mu.Unlock()
	}
	return nil
}

func (t *HTTPTransport) dispatch(message *HiveMessage) {
	if message == nil {
		return
	}
	dispatchNoiseMessage(t.BusEvents, t.HiveEvents, *message, &t.streams)
}

func dispatchNoiseMessage(bus chan Event, hive chan HiveMessage, message HiveMessage, streams *runtimeStreams) {
	switch message.MsgType {
	case "bus":
		event := Event{Name: fmt.Sprint(message.Payload["type"]), Data: mapValue(message.Payload["data"]), Context: mapValue(message.Payload["context"]), Raw: message}
		streams.bus.publish(event)
		select {
		case bus <- event:
		default:
		}
	case "query", "cascade", "bin", "broadcast", "propagate", "escalate", "intercom", "rendezvous":
		// The five mesh kinds and BINARY used to fall off the end of this
		// switch with no case and no log line: a hub relaying them had nobody
		// listening. ListenHive and ListenBinary filter this stream.
		streams.hive.publish(message)
		select {
		case hive <- message:
		default:
		}
	}
}

func (t *HTTPTransport) beginConnection() {
	t.mu.Lock()
	t.connected, t.handshake = false, false
	t.noise = nil
	t.lastError = nil
	t.closedRefused, t.closedKeyRejected = false, false
	t.connection.begin(time.Now())
	t.mu.Unlock()
}

func (t *HTTPTransport) completeConnection() {
	t.mu.Lock()
	t.connection.complete(time.Now())
	t.mu.Unlock()
}

// readVerdict reads the current Noise channel's verdict on err outside t.mu:
// the channel's lock can be held through a whole HTTP write (up to
// noiseSendTimeout), and Healthcheck and ClosedRefused must not wait on it.
// It returns the channel it read, so the caller stores the verdict only while
// that channel is still the session's.
func (t *HTTPTransport) readVerdict(err error) (channel *noiseChannel, refused, rejected bool) {
	t.mu.RLock()
	channel = t.noise
	t.mu.RUnlock()
	if channel != nil {
		refused, rejected = channel.verdict(err)
	}
	return channel, refused, rejected
}

func (t *HTTPTransport) failConnection(err error) {
	channel, refused, rejected := t.readVerdict(err)
	t.mu.Lock()
	t.failLocked(channel, refused, rejected, err)
	t.mu.Unlock()
}

// failSession is failConnection for the session channel belongs to only: a
// failure reported late, by a write that finished after its caller left, must
// not end a session that has replaced it, nor end the same one twice.
func (t *HTTPTransport) failSession(channel *noiseChannel, err error) {
	refused, rejected := channel.verdict(err)
	t.mu.Lock()
	if t.noise == channel {
		t.failLocked(channel, refused, rejected, err)
	}
	t.mu.Unlock()
}

// failLocked ends the session with err, t.mu held; refused and rejected are
// channel's verdict on err, kept while channel is still the session's.
func (t *HTTPTransport) failLocked(channel *noiseChannel, refused, rejected bool, err error) {
	if channel != nil && t.noise == channel {
		// Read once, by the failure that ended the session.
		t.closedRefused, t.closedKeyRejected = refused, rejected
	}
	t.connected, t.handshake = false, false
	t.noise = nil
	t.lastError = err
	t.connection.fail(time.Now(), err)
}

type connectionTelemetry struct {
	started time.Time
	opened  time.Time
	info    TransportConnectionInfo
}

func (c connectionTelemetry) snapshot() TransportConnectionInfo {
	if c.info.Phase == "" {
		return TransportConnectionInfo{Phase: ConnectionIdle}
	}
	return c.info
}

func (c *connectionTelemetry) begin(now time.Time) {
	c.started = now
	c.opened = time.Time{}
	c.info = TransportConnectionInfo{
		Phase:     ConnectionConnecting,
		StartedAt: now,
	}
}

func (c *connectionTelemetry) markOpen(now time.Time, socket bool) {
	if c.started.IsZero() {
		c.begin(now)
	}
	if !c.opened.IsZero() {
		return
	}
	c.opened = now
	openMS := elapsedMS(c.started, now)
	c.info.Phase = ConnectionHandshake
	c.info.TransportOpenMS = openMS
	if socket {
		c.info.SocketOpenMS = openMS
	}
}

func (c *connectionTelemetry) complete(now time.Time) {
	opened := c.opened
	if opened.IsZero() {
		opened = c.started
	}
	if opened.IsZero() {
		opened = now
	}
	started := c.started
	if started.IsZero() {
		started = opened
	}
	c.info.Phase = ConnectionReady
	c.info.ConnectedAt = now
	c.info.HandshakeMS = elapsedMS(opened, now)
	c.info.ConnectMS = elapsedMS(started, now)
	c.info.LastError = ""
}

func (c *connectionTelemetry) fail(now time.Time, err error) {
	started := c.started
	if started.IsZero() {
		started = now
	}
	c.info.Phase = ConnectionError
	c.info.ConnectMS = elapsedMS(started, now)
	if err != nil {
		c.info.LastError = err.Error()
	}
}

func (c *connectionTelemetry) close() {
	if c.info.Phase == "" {
		c.info.Phase = ConnectionClosed
		return
	}
	c.info.Phase = ConnectionClosed
}

func elapsedMS(start time.Time, end time.Time) float64 {
	if start.IsZero() || end.Before(start) {
		return 0
	}
	return float64(end.Sub(start).Microseconds()) / 1000
}

func (t *HTTPTransport) sendHiveMessage(ctx context.Context, message HiveMessage, _ bool) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := lockToSend(ctx, &t.lifecycleMu); err != nil {
		return err
	}
	defer t.lifecycleMu.Unlock()
	t.mu.RLock()
	channel := t.noise
	connected := t.connected
	t.mu.RUnlock()
	if channel == nil || !connected {
		return notSent(fmt.Errorf("%w: HTTP transport is not connected", ErrConnection))
	}
	retire := func(err error) { t.failSession(channel, err) }
	if err := channel.sendRetiring(ctx, message, retire); err != nil {
		if !errors.Is(err, errNothingSent) && !errors.Is(err, errFinishing) {
			retire(err)
		}
		return err
	}
	return nil
}

func (t *HTTPTransport) writeFrame(ctx context.Context, raw []byte, binary bool) error {
	form := url.Values{}
	if binary {
		form.Set("message", base64.StdEncoding.EncodeToString(raw))
		form.Set("binary", "1")
	} else {
		form.Set("message", string(raw))
	}
	_, err := t.request(ctx, http.MethodPost, "/send_message", form)
	return err
}

func (t *HTTPTransport) request(ctx context.Context, method, path string, form url.Values) (map[string]any, error) {
	endpoint := t.BaseURL() + path + "?authorization=" + url.QueryEscape(t.Authorization())
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewBufferString(form.Encode()))
	if err != nil {
		return nil, scrubTransportError(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	// The URL holds the access key. Connect stored a copy of the client that
	// follows no redirect, but HTTPClient is an exported field: a client
	// assigned after Connect would bring its own redirect policy back. So the
	// policy is set again on a copy for every request, as the control client
	// does; the caller's client is not changed, and its transport, jar and
	// timeout apply as before. The 3xx answer is then an error below.
	resp, err := withoutRedirects(t.HTTPClient).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConnection, scrubTransportError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// The hub turned the credentials away, as a WebSocket upgrade answered
		// so does; during a KK exchange, Connect follows it with XX.
		return nil, fmt.Errorf("%w: %w: HTTP %s status %d", ErrConnection, ErrHubRefused, path, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%w: HTTP %s status %d", ErrConnection, path, resp.StatusCode)
	}
	var body map[string]any
	decoder := json.NewDecoder(resp.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil || body == nil {
		return nil, fmt.Errorf("%w: malformed HTTP %s response", ErrProtocol, path)
	}
	// The upstream no-session reply confirms a lost cleanup acknowledgment.
	// Match its complete shape only on disconnect; other refusals stay errors.
	if path == "/disconnect" && len(body) == 1 && body["error"] == "Already Disconnected" {
		return body, nil
	}
	if _, failed := body["error"]; failed {
		return nil, fmt.Errorf("%w: HTTP %s rejected by the hub", ErrRuntime, path)
	}
	switch path {
	case "/connect":
		if body["status"] != "Connected" {
			return nil, fmt.Errorf("%w: HTTP connect was not acknowledged", ErrProtocol)
		}
	case "/send_message":
		if body["status"] != "message sent" && body["status"] != "buffered" {
			return nil, fmt.Errorf("%w: HTTP send was not acknowledged", ErrProtocol)
		}
	case "/disconnect":
		if body["status"] != "Disconnected" || body["ok"] == false {
			return nil, fmt.Errorf("%w: HTTP disconnect was not acknowledged", ErrProtocol)
		}
	}
	return body, nil
}

// withoutRedirects returns a copy of client (http.DefaultClient for nil) that
// hands a 3xx answer back instead of following it. The copy sends through the
// client's transport and shares its jar; client itself keeps its CheckRedirect.
func withoutRedirects(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	scoped := *client
	scoped.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	next := scoped.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	scoped.Transport = noLocation{next: next}
	return &scoped
}

// noLocation hands a 3xx answer on without its Location header. net/http
// parses that header before it asks CheckRedirect, and an address it cannot
// parse goes into the error whole: where the redirect pointed, and the access
// key when the answer repeats the request's query. Without the header the
// answer is returned as it is, and its status is the error.
type noLocation struct{ next http.RoundTripper }

func (t noLocation) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if resp != nil && resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		resp.Header.Del("Location")
	}
	return resp, err
}

func mapValue(raw any) map[string]any {
	if value, ok := raw.(map[string]any); ok {
		return value
	}
	return map[string]any{}
}

func truthy(raw any) bool {
	value, ok := raw.(bool)
	return ok && value
}

// scrubTransportError removes the query string from a *url.Error's URL so a
// wrapped transport error never carries the ?authorization=<base64(user-agent:
// access key)> data-plane credential into LastError, which ConnectionInfo() and
// Healthcheck() serialize to JSON. Non-URL errors are returned unchanged.
func scrubTransportError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		cleaned := *urlErr
		cleaned.URL = stripURLQuery(urlErr.URL)
		return &cleaned
	}
	return err
}

// stripURLQuery returns rawURL without its query string or fragment.
func stripURLQuery(rawURL string) string {
	if rawURL == "" {
		return rawURL
	}
	if parsed, err := url.Parse(rawURL); err == nil {
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed.String()
	}
	if idx := strings.IndexAny(rawURL, "?#"); idx >= 0 {
		return rawURL[:idx]
	}
	return rawURL
}
