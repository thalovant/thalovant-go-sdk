package thalovant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Client struct {
	Identity       Identity
	Transport      RuntimeTransport
	ConnectTimeout time.Duration
	connectionGate contextMutex
	// linkProof is not 0 when this client has had a ready link since it was
	// last closed and since a question last waited a whole window in vain. Only
	// then does a question wait for the link to come back. It numbers the
	// latest such link (linksProven counts them), so a wait that ends takes
	// back only what it knew when it began.
	linkProof   atomic.Uint64
	linksProven atomic.Uint64
	// closes counts the caller's own Close calls, ends those of a session that
	// lets go of its link too.
	closes, ends atomic.Uint64
	replyIDsMu   sync.Mutex
	replyIDs     map[replyCorrelation]struct{}
	// untrackedSends records when each fire-and-forget utterance went out;
	// see utterancesInFlight.
	untrackedSends []time.Time

	// The conversation each session id is in the middle of. A hub is stateless
	// for a named session, so what the last turn activated comes back on
	// ovos.utterance.handled and has to be sent again with the next utterance
	// or it is gone.
	conversationsMu sync.Mutex
	conversations   map[string]*conversationEntry
	conversationSeq uint64
}

// conversationEntry is one conversation, however many session ids reach it.
// Filed as separate entries per id they aged and were evicted separately, so
// a caller using the evicted alias lost the carry while one using its partner
// kept it -- and the bound counted names rather than conversations.
type conversationEntry struct {
	group []string
	kept  map[string]any
	seq   uint64
}

// maxRememberedConversations bounds the map above: a long-lived client handed
// a fresh session id per turn must not accumulate one entry per turn for ever.
// A satellite runs one session for its whole life.
const maxRememberedConversations = 32

// maxConversationAliases bounds the names one conversation answers to. A hub
// free to answer under a fresh translated id (HIVEMIND-BRIDGE-1 §4) adds one
// alias per turn, and the group counts once, so without this the bound above
// limits conversations but not names.
const maxConversationAliases = 8

// rememberConversation keeps the session a hub returned, to send with the next
// utterance in that session.
func (c *Client) rememberConversation(sessionIDs []string, eventContext Context) {
	session := sessionFromContext(eventContext)
	kept := make(map[string]any)
	for _, field := range ConversationSessionFields {
		if value, ok := session[field]; ok && carriedValue(value) {
			kept[field] = value
		}
	}

	keys := make([]string, 0, len(sessionIDs))
	seen := make(map[string]bool, len(sessionIDs))
	for _, id := range sessionIDs {
		// Guarded here and not only at the call site: " " is a key every
		// conversation would share, so one blank alias merges unrelated
		// carried state. A hub that answers with whitespace has said nothing.
		if strings.TrimSpace(id) == "" && id != "" {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		keys = append(keys, id)
	}
	if len(keys) == 0 {
		return
	}

	c.conversationsMu.Lock()
	defer c.conversationsMu.Unlock()
	// Take over every id these already reach rather than dropping them: a turn
	// the caller continued under the hub's id must not forget the id a
	// satellite still uses for the same conversation.
	for i := 0; i < len(keys); i++ {
		previous, ok := c.conversations[keys[i]]
		if !ok {
			continue
		}
		for _, sibling := range previous.group {
			delete(c.conversations, sibling)
			if !seen[sibling] {
				seen[sibling] = true
				keys = append(keys, sibling)
			}
		}
		delete(c.conversations, keys[i])
	}
	// Forgetting is the state, not the absence of one: a turn that ended with
	// nothing active must not leave the old entry behind to resurrect it.
	if len(kept) == 0 {
		for _, key := range keys {
			delete(c.conversations, key)
		}
		return
	}
	if len(keys) > maxConversationAliases {
		// This turn's ids come first, inherited ones after, so the tail is the
		// stalest and the id the next turn will send is kept.
		keys = keys[:maxConversationAliases]
	}
	if c.conversations == nil {
		c.conversations = make(map[string]*conversationEntry)
	}
	c.conversationSeq++
	entry := &conversationEntry{group: keys, kept: kept, seq: c.conversationSeq}
	for _, key := range keys {
		c.conversations[key] = entry
	}
	c.evictOldestConversationsLocked()
}

// evictOldestConversationsLocked drops whole conversations, oldest first, until
// the bound holds. Ranging a Go map to pick a victim evicted an *arbitrary*
// entry -- iteration order is randomised -- so storing a second alias could
// delete the first and the next turn found no carry.
func (c *Client) evictOldestConversationsLocked() {
	for {
		distinct := make(map[uint64]*conversationEntry, len(c.conversations))
		for _, entry := range c.conversations {
			distinct[entry.seq] = entry
		}
		if len(distinct) <= maxRememberedConversations {
			return
		}
		var oldest *conversationEntry
		for _, entry := range distinct {
			if oldest == nil || entry.seq < oldest.seq {
				oldest = entry
			}
		}
		for _, key := range oldest.group {
			delete(c.conversations, key)
		}
	}
}

// continueConversation puts the last turn's conversation state back into this
// turn's context.
func (c *Client) continueConversation(eventContext Context, sessionID string) Context {
	c.conversationsMu.Lock()
	entry, ok := c.conversations[sessionID]
	if ok {
		// Most recently used: a client juggling more conversations than the
		// bound keeps the ones it is actually using.
		c.conversationSeq++
		entry.seq = c.conversationSeq
	}
	c.conversationsMu.Unlock()
	if !ok {
		return eventContext
	}
	next := MergeContext(eventContext, nil)
	next["session"] = CarryConversation(entry.kept, sessionFromContext(next))
	return next
}

// Ask request IDs and cascade query IDs are independent matching namespaces.
type replyCorrelation struct {
	query bool
	id    string
}

// utterancesInFlight counts the utterances this client may still have
// refused, for a denial that carries no request id: asks and queries while
// they wait, and a fire-and-forget utterance for untrackedUtteranceGrace
// after it was sent -- its refusal could land while an ask is waiting.
// recordUntrackedSend notes a fire-and-forget utterance, pruning as it goes: a
// client that only ever sends and never asks would otherwise keep one entry per
// send for as long as it lives.
func (c *Client) recordUntrackedSend() {
	c.replyIDsMu.Lock()
	defer c.replyIDsMu.Unlock()
	c.untrackedSends = append(c.untrackedSends, time.Now())
	c.pruneUntrackedSendsLocked()
}

// pruneUntrackedSendsLocked drops what is past the grace window, and any excess
// beyond the cap. The caller holds replyIDsMu.
func (c *Client) pruneUntrackedSendsLocked() {
	cutoff := time.Now().Add(-untrackedUtteranceGrace)
	kept := c.untrackedSends[:0]
	for _, sent := range c.untrackedSends {
		if sent.After(cutoff) {
			kept = append(kept, sent)
		}
	}
	if len(kept) > 1024 {
		kept = kept[len(kept)-1024:]
	}
	c.untrackedSends = kept
}

func (c *Client) utterancesInFlight() (asks, queries, sends int) {
	c.replyIDsMu.Lock()
	defer c.replyIDsMu.Unlock()
	for key := range c.replyIDs {
		if key.query {
			queries++
		} else {
			asks++
		}
	}
	c.pruneUntrackedSendsLocked()
	return asks, queries, len(c.untrackedSends)
}

func (c *Client) reserveReplyID(query bool, id string) (func(), error) {
	c.replyIDsMu.Lock()
	defer c.replyIDsMu.Unlock()
	key := replyCorrelation{query: query, id: id}
	if _, active := c.replyIDs[key]; active {
		return nil, fmt.Errorf("%w: reply correlation ID is already active on this client", ErrRuntime)
	}
	if c.replyIDs == nil {
		c.replyIDs = make(map[replyCorrelation]struct{})
	}
	c.replyIDs[key] = struct{}{}
	return func() {
		c.replyIDsMu.Lock()
		defer c.replyIDsMu.Unlock()
		delete(c.replyIDs, key)
	}, nil
}

type ClientOptions struct {
	Protocol       HubProtocol
	ConnectTimeout time.Duration
	// AllowCleartext lets the WSS transport use a ws:// endpoint on a host
	// that is not loopback (WSSTransport.AllowCleartext). The access key is
	// then readable on the path, so set it only on a network you trust.
	// False, the default, refuses such an endpoint when the client connects
	// (ErrCleartextRefused).
	AllowCleartext bool
}

func NewClient(identity Identity) *Client {
	return &Client{Identity: identity, Transport: NewHTTPTransport(identity)}
}

func NewClientWithOptions(identity Identity, opts ClientOptions) (*Client, error) {
	protocol := opts.Protocol
	if protocol == "" {
		selected, err := defaultRuntimeProtocol(identity)
		if err != nil {
			return nil, err
		}
		protocol = selected
	}
	switch protocol {
	case ProtocolHTTPS:
		return &Client{Identity: identity, Transport: NewHTTPTransport(identity), ConnectTimeout: opts.ConnectTimeout}, nil
	case ProtocolWSS:
		if identity.EndpointFor(ProtocolWSS) == "" {
			return nil, fmt.Errorf("%w: identity does not include a WSS endpoint", ErrProtocol)
		}
		transport := NewWSSTransport(identity)
		transport.AllowCleartext = opts.AllowCleartext
		return &Client{Identity: identity, Transport: transport, ConnectTimeout: opts.ConnectTimeout}, nil
	case ProtocolMQTT:
		transport, err := NewMQTTTransport(identity)
		if err != nil {
			return nil, err
		}
		return &Client{Identity: identity, Transport: transport, ConnectTimeout: opts.ConnectTimeout}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported protocol %s", ErrProtocol, protocol)
	}
}

func NewClientFromFile(path string) (*Client, error) {
	identity, err := IdentityFromFile(path)
	if err != nil {
		return nil, err
	}
	return NewClientWithOptions(identity, ClientOptions{})
}

func NewClientFromEnv() (*Client, error) {
	identity, err := IdentityFromEnv("THALOVANT_")
	if err != nil {
		return nil, err
	}
	return NewClientWithOptions(identity, ClientOptions{})
}

func NewClientFromConfig(path string, profile string) (*Client, error) {
	identity, err := IdentityFromConfig(path, profile)
	if err != nil {
		return nil, err
	}
	return NewClientWithOptions(identity, ClientOptions{})
}

func defaultRuntimeProtocol(identity Identity) (HubProtocol, error) {
	for _, protocol := range DefaultProtocolPreference {
		switch protocol {
		case ProtocolWSS:
			if identity.SupportsProtocol(ProtocolWSS) && identity.EndpointFor(ProtocolWSS) != "" {
				return ProtocolWSS, nil
			}
		case ProtocolHTTPS:
			if identity.SupportsProtocol(ProtocolHTTPS) || identity.EndpointFor(ProtocolHTTPS) != "" {
				return ProtocolHTTPS, nil
			}
		case ProtocolMQTT:
			if identity.SupportsProtocol(ProtocolMQTT) && identity.MQTT != nil {
				return ProtocolMQTT, nil
			}
		}
	}
	return "", fmt.Errorf("%w: identity does not include a usable WSS, HTTPS, or MQTT endpoint", ErrProtocol)
}

func (c *Client) Connect(ctx context.Context) error {
	timeout := c.connectTimeout()
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := c.connectionGate.Lock(connectCtx); err != nil {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	// The worker retains ownership through cleanup, even if a custom
	// transport ignores cancellation. A later caller cannot race its teardown.
	result := make(chan error, 1)
	go func() {
		defer c.connectionGate.Unlock()
		var err error
		health := c.Transport.Healthcheck()
		if connectCtx.Err() != nil {
			err = fmt.Errorf("%w: %w", ErrTimeout, connectCtx.Err())
		} else if health.Connected && health.HandshakeComplete {
			c.proveLink()
			result <- nil
			return
		} else {
			err = c.Transport.Connect(connectCtx)
		}
		if err == nil {
			health := c.Transport.Healthcheck()
			if !health.Connected || !health.HandshakeComplete {
				err = c.closedBeforeReady()
			}
		}
		if connectCtx.Err() != nil {
			err = fmt.Errorf("%w: %w", ErrTimeout, connectCtx.Err())
		}
		if err != nil {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = c.Transport.Disconnect(cleanupCtx)
			cleanupCancel()
		} else {
			c.proveLink()
		}
		result <- err
	}()
	select {
	case err := <-result:
		if connectCtx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrTimeout, connectCtx.Err())
		}
		return err
	case <-connectCtx.Done():
		return fmt.Errorf("%w: %w", ErrTimeout, connectCtx.Err())
	}
}

// ConnectWithInfo includes diagnostic collection in the connection deadline.
// A timed-out custom getter retains operation ownership until it returns.
func (c *Client) ConnectWithInfo(ctx context.Context) (TransportConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, c.connectTimeout())
	defer cancel()
	connectErr := c.Connect(ctx)
	if ctx.Err() != nil {
		return TransportConnectionInfo{}, errors.Join(connectErr, fmt.Errorf("%w: %w", ErrTimeout, ctx.Err()))
	}
	information := make(chan TransportConnectionInfo, 1)
	if err := c.runOwned(ctx, false, func() error {
		information <- c.Transport.ConnectionInfo()
		return nil
	}); err != nil {
		return TransportConnectionInfo{}, errors.Join(connectErr, err)
	}
	return <-information, connectErr
}

func (c *Client) ConnectionInfo() TransportConnectionInfo {
	return c.Transport.ConnectionInfo()
}

func (c *Client) Close(ctx context.Context) error {
	c.closes.Add(1)
	return c.closeLink(ctx)
}

// closeLink is Close for a session that gives up its link, which is not its
// caller hanging up.
func (c *Client) closeLink(ctx context.Context) error {
	c.ends.Add(1)
	c.linkProof.Store(0)
	closeCtx, cancel := context.WithTimeout(ctx, c.connectTimeout())
	defer cancel()
	return c.runOwned(closeCtx, false, func() error {
		// Again, now that a Connect that was already running is done: it
		// recorded its link after the line above.
		c.linkProof.Store(0)
		return c.Transport.Disconnect(closeCtx)
	})
}

// proveLink records that this client has just had a link up.
func (c *Client) proveLink() { c.linkProof.Store(c.linksProven.Add(1)) }

// runOwned bounds the caller while retaining the transport until a custom
// implementation has actually stopped. A queued caller never owns cleanup.
func (c *Client) runOwned(ctx context.Context, cleanupOnError bool, operation func() error) error {
	waiting, stopWaiting := admission(ctx)
	err := c.connectionGate.Lock(waiting)
	stopWaiting()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	result := make(chan error, 1)
	go func() {
		defer c.connectionGate.Unlock()
		err := operation()
		// A send withdrawn before any of it was written -- a reply still
		// queued at its deadline -- leaves the transport sound, and tearing
		// the link down for it would only force a reconnect; so does one that
		// finished writing after its caller gave up, since a frame being
		// written is always finished whole. Anything else that failed is
		// cleaned up as before.
		nothingSent := errors.Is(err, errNothingSent) || errors.Is(err, errFinishing)
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
		}
		if err != nil && cleanupOnError && !nothingSent {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = c.Transport.Disconnect(cleanupCtx)
			cancel()
		}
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

// Healthcheck reports the link's health. It never reports a link the hub
// refused as up: on a WebSocket link that has just opened with an XX
// handshake it first waits for the hub's word, as HealthcheckContext does,
// for at most DefaultHubSettle after the handshake. A refused link reads not
// connected, with the refusal as LastError. Use HealthcheckContext to bound
// the wait or to get the refusal as an error.
func (c *Client) Healthcheck() TransportHealth {
	health, _ := c.HealthcheckContext(context.Background())
	return health
}

// Emit sends one event and does not wait for an answer. It returns nil only
// when the frame was written and the hub is known to hold the session: on a
// WebSocket link the hub has not spoken on since an XX handshake, that is up
// to DefaultHubSettle after the handshake. A hub that refused the link is
// ErrHubRefused, or a *ClientKeyRejectedError when it refused this client's
// key; a link that dropped before the hub's word is ErrConnection. The frame
// is written once and never again. A nil return says the hub kept the
// connection, not that it acted on the event.
func (c *Client) Emit(ctx context.Context, eventType string, data Data, eventContext Context) error {
	return c.emitOwned(ctx, true, eventType, data, eventContext)
}

// emitOwned is Emit. Without cleanupOnError a failure leaves the link to the
// question that is using it.
func (c *Client) emitOwned(ctx context.Context, cleanupOnError bool, eventType string, data Data, eventContext Context) error {
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if eventType != EventRecognizerLoopUtterance {
		return c.publish(sendCtx, cleanupOnError, func(writing context.Context) error {
			return c.Transport.EmitBus(writing, eventType, data, c.contextWithIdentityMetadata(eventContext))
		})
	}
	// A fire-and-forget utterance: nothing will wait on it, but the hub may
	// refuse it, and that refusal carries no request id.
	//
	// Recorded once the connection is up and immediately before the publish.
	// Connecting can wait on a transport and its handshake, and starting the
	// window there would spend the grace on it -- leaving a denial to land
	// after it, where an unrelated ask would take it. A connect that fails
	// publishes nothing, so it records nothing.
	//
	// A publish that errors keeps its record: the transport can fail after the
	// hub already holds the frame, and the hub refuses what it holds. A record
	// that need not have been there costs an ask its deadline; a missing one
	// ends a question the hub never refused.
	return c.publish(sendCtx, cleanupOnError, func(writing context.Context) error {
		c.recordUntrackedSend()
		return c.Transport.EmitBus(writing, eventType, data, c.contextWithIdentityMetadata(eventContext))
	})
}

// Reply answers an event the hub sent, back along the route it came
// (OVOS-MSG-1 §5.2). The reply carries a deep copy of the event's context as
// the hub sent it -- its session, its request id, everything a skill waiting
// on the answer matches -- with the routing turned round by ReplyContext.
// eventContext entries, when given, are laid over the copy before the turn.
// Like Emit, a reply is never replayed.
func (c *Client) Reply(ctx context.Context, event Event, msgType string, data Data, eventContext Context) error {
	msgType = strings.TrimSpace(msgType)
	if msgType == "" {
		return fmt.Errorf("%w: a reply needs a message type", ErrRuntime)
	}
	return c.Emit(ctx, msgType, data, replyTo(event, eventContext))
}

// ReplyContext is the context of a reply to a message that carried
// eventContext (OVOS-MSG-1 §5.2): a deep copy, so the reply keeps the
// request's session and everything else it said, with the routing turned
// round. The reply goes to whoever sent the request ("destination" becomes the
// old "source") and comes from whoever it was sent to ("source" becomes the old
// "destination", its first entry when that is a list). A request with a
// destination and no source gets a reply with no destination: keeping the old
// one would address the reply to its own sender. A hub uses this to route the
// answer back to the peer that asked, across bridges and NAT. Otherwise a key
// that is absent or null stays as it was.
func ReplyContext(eventContext Context) Context {
	swapped := Context(deepCopyMap(eventContext))
	source, destination := swapped["source"], swapped["destination"]
	if destination != nil {
		if entries, ok := destination.([]any); ok && len(entries) > 0 {
			swapped["source"] = entries[0]
		} else if entries, ok := destination.([]string); ok && len(entries) > 0 {
			swapped["source"] = entries[0]
		} else {
			swapped["source"] = destination
		}
	}
	if source != nil {
		swapped["destination"] = source
	} else if destination != nil {
		// Nobody to send it back to: the request said who it was for, not
		// who sent it.
		delete(swapped, "destination")
	}
	return swapped
}

// replyTo is the context of a reply to event: the context the hub sent, with
// the caller's entries laid over it, turned round.
func replyTo(event Event, eventContext Context) Context {
	base := Context(deepCopyMap(event.Context))
	for key, value := range eventContext {
		base[key] = deepCopyValue(value)
	}
	return ReplyContext(base)
}

// deepCopyMap copies a decoded JSON object all the way down, so a reply never
// shares a map or a slice with the event every other subscriber also holds.
func deepCopyMap[M ~map[string]any](source M) map[string]any {
	copied := make(map[string]any, len(source))
	for key, value := range source {
		copied[key] = deepCopyValue(value)
	}
	return copied
}

func deepCopyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return deepCopyMap(typed)
	case Context:
		return Context(deepCopyMap(typed))
	case Data:
		return Data(deepCopyMap(typed))
	case []any:
		copied := make([]any, len(typed))
		for index, item := range typed {
			copied[index] = deepCopyValue(item)
		}
		return copied
	case []string:
		return append([]string(nil), typed...)
	case map[string]string:
		copied := make(map[string]string, len(typed))
		for key, item := range typed {
			copied[key] = item
		}
		return copied
	}
	return value
}

// ClosedRefused reports whether the hub closed this client's last connection
// the way it refuses credentials: a close with no status, 1000, 1005 or 1008.
// It is only a verdict on the credentials when the close came right after the
// handshake -- a hub that does not know a client's static key says so only by
// closing then, and a hub shutting down later closes with 1000 too -- which is
// how HubSession's settle window reads it. It is false for a transport that
// cannot tell.
func (c *Client) ClosedRefused() bool {
	if refuser, ok := c.Transport.(interface{ ClosedRefused() bool }); ok {
		return refuser.ClosedRefused()
	}
	return false
}

// keyRejection is the hub refusing this client's own key on the last
// connection, or nil: a refusal right as an XX handshake ended, with nothing
// from the hub in between.
func (c *Client) keyRejection() error {
	if rejecter, ok := c.Transport.(interface{ keyRejection() error }); ok {
		return rejecter.keyRejection()
	}
	return nil
}

// closedBeforeReady is the error for a transport that finished its handshake
// and was closed before Connect could look at it. The close landed inside the
// settle window as surely as one a moment later, so it is read the same way
// HubSession reads that one: the transport recorded its verdict with the
// close, and a slow scheduler between the two must not turn a refusal, or a
// rejected client key, into a plain failure.
func (c *Client) closedBeforeReady() error {
	if err := c.keyRejection(); err != nil {
		return err
	}
	if c.ClosedRefused() {
		return fmt.Errorf("%w: %w: the hub closed the link right after the handshake: it does not accept these credentials, or not yet", ErrConnection, ErrHubRefused)
	}
	return fmt.Errorf("%w: transport returned before authenticated readiness", ErrConnection)
}

// emit publishes without recording a fire-and-forget utterance: the ask uses
// it for its own, which it tracks for as long as it waits. It does not wait
// for the hub's word on the link either: an ask waits for its answer, and
// fails when none comes.
func (c *Client) emit(ctx context.Context, eventType string, data Data, eventContext Context) error {
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return c.runOwned(sendCtx, true, func() error {
		if err := questionSendOf(sendCtx).begin(); err != nil {
			return err
		}
		return c.Transport.EmitBus(sendCtx, eventType, data, c.contextWithIdentityMetadata(eventContext))
	})
}

func (c *Client) contextWithIdentityMetadata(eventContext Context) Context {
	if len(c.Identity.Metadata) == 0 {
		return eventContext
	}
	context := MergeContext(eventContext, nil)
	metadata := mapValue(context["metadata"])
	for key, value := range c.Identity.Metadata {
		if _, exists := metadata[key]; !exists {
			metadata[key] = value
		}
	}
	context["metadata"] = metadata
	return context
}

func (c *Client) SendUtterance(ctx context.Context, text string, opts RequestOptions) error {
	prompt := strings.TrimSpace(text)
	if prompt == "" {
		return fmt.Errorf("send utterance requires non-empty text")
	}
	lang := opts.Lang
	if lang == "" {
		lang = "en-us"
	}
	requestID := opts.RequestID
	if requestID == "" {
		requestID = NewRequestID()
	}
	eventContext := ContextWithCorrelation(opts.Context, opts.SessionID, c.Identity.SiteID, lang, requestID)
	return c.Emit(ctx, EventRecognizerLoopUtterance, UtterancePayload(prompt, lang), eventContext)
}

func (c *Client) SendAction(ctx context.Context, payload string, opts ActionOptions) error {
	prompt := strings.TrimSpace(payload)
	if prompt == "" {
		return fmt.Errorf("send action requires non-empty payload")
	}
	requestOpts := RequestOptions{
		Lang:      opts.Lang,
		Context:   MergeContext(opts.Context, Context{"input": map[string]any{"kind": "action", "title": opts.Title, "payload": prompt}}),
		SessionID: opts.SessionID,
		RequestID: opts.RequestID,
	}
	return c.SendUtterance(ctx, prompt, requestOpts)
}

func (c *Client) SendCode(ctx context.Context, value string, opts CodeOptions) error {
	code := strings.TrimSpace(value)
	if code == "" {
		return fmt.Errorf("send code requires non-empty value")
	}
	lang := opts.Lang
	if lang == "" {
		lang = "en-us"
	}
	requestID := opts.RequestID
	if requestID == "" {
		requestID = NewRequestID()
	}
	kind := opts.Kind
	if kind == "" {
		kind = "code"
	}
	input := map[string]any{"kind": kind, "label": opts.Label, "value": code, "exact": true}
	eventContext := ContextWithCorrelation(MergeContext(opts.Context, Context{"input": input}), opts.SessionID, c.Identity.SiteID, lang, requestID)
	data := UtterancePayload(code, lang)
	data["input"] = input
	return c.Emit(ctx, EventRecognizerLoopUtterance, data, eventContext)
}

// AskOptions extends RequestOptions without changing existing keyed or unkeyed
// RequestOptions literals. Zero settlement values use the family defaults.
type AskOptions struct {
	STTLang  string
	Pipeline []string
	Location map[string]any
	RequestOptions
	ReplySettle    time.Duration
	EmptyReplyWait time.Duration
}

func (c *Client) Ask(ctx context.Context, text string, opts RequestOptions) (Reply, error) {
	return c.AskWithOptions(ctx, text, AskOptions{RequestOptions: opts})
}

func (c *Client) AskWithOptions(ctx context.Context, text string, opts AskOptions) (Reply, error) {
	return c.askWithBudget(ctx, text, opts, opts.Timeout <= 0, time.Time{}, nil)
}

// askWithBudget is AskWithOptions for a session too: implicit says the caller
// gave no timeout, by is when the question's time ends (opts.Timeout from now
// when it is zero), and wait is the recovery window the session already opened
// for this question, which goes on here, nil when it opened none.
func (c *Client) askWithBudget(ctx context.Context, text string, opts AskOptions, implicit bool, by time.Time, wait *questionWait) (_ Reply, err error) {
	prompt := strings.TrimSpace(text)
	if prompt == "" {
		return Reply{}, fmt.Errorf("ask requires non-empty text")
	}
	lang := opts.Lang
	if lang == "" {
		lang = "en-us"
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	settleWait := opts.ReplySettle
	if settleWait == 0 {
		settleWait = 250 * time.Millisecond
	}
	emptyWait := opts.EmptyReplyWait
	if emptyWait == 0 {
		emptyWait = 5 * time.Second
	}
	requestID := opts.RequestID
	if requestID == "" {
		requestID = NewRequestID()
	}
	releaseID, err := c.reserveReplyID(false, requestID)
	if err != nil {
		return Reply{}, err
	}
	defer releaseID()
	askSessionID := opts.SessionID
	if askSessionID == "" {
		askSessionID = NewSessionID()
	}
	eventContext := ContextWithCorrelation(c.continueConversation(RequestContext(opts.Context, RequestContextOptions{STTLang: opts.STTLang, Pipeline: opts.Pipeline, Location: opts.Location}), askSessionID), askSessionID, c.Identity.SiteID, lang, requestID)
	parent := ctx
	if by.IsZero() {
		by = time.Now().Add(timeout)
	}
	ctx, cancel := context.WithDeadline(parent, by)
	// The send keeps its original bound. Only the reply collector can wait longer.
	collecting := ctx
	var cancelGrace context.CancelFunc
	var monitor <-chan time.Time
	var watching *time.Ticker
	var acknowledged atomic.Bool
	defer func() {
		if watching != nil {
			watching.Stop()
		}
		if cancelGrace != nil {
			cancelGrace()
		}
	}()
	var admitted atomic.Bool
	defer cancel()
	// A link that was up and dropped is waited for, briefly: see question.go.
	ends := c.ends.Load()
	stopped := func() bool { return c.ends.Load() != ends }
	proof := c.linkProof.Load()
	proven := proof != 0
	if wait != nil {
		// This connection came up inside the window: running out of the rest of
		// it takes nothing back.
		proof = 0
	}
	send := &questionSend{}
	defer func() {
		// Whatever ended the ask, a question that is still queued stays unsent.
		if err != nil && send.withdraw() {
			err = &unsentError{err: err}
		}
	}()
	deadline, _ := ctx.Deadline()
	send.writeBy(deadline)
	sending := withQuestionSend(ctx, send)
	reach := func(cause error) error {
		if !proven || ctx.Err() != nil || stopped() || !questionWorthWaitingFor(cause) {
			return cause
		}
		if wait == nil {
			proof = c.linkProof.Load()
			wait = newQuestionWait(deadline)
		}
		err, spent := wait.until(ctx, stopped, cause, c.Connect)
		if spent && wait.whole {
			// Unless a connection has succeeded since the window opened.
			c.linkProof.CompareAndSwap(proof, 0)
		}
		return err
	}
	connecting, stopConnecting := ctx, func() {}
	if wait != nil {
		connecting, stopConnecting = context.WithDeadline(ctx, wait.sendBy)
	}
	err = c.Connect(connecting)
	stopConnecting()
	if err != nil {
		if err := reach(err); err != nil {
			return Reply{}, err
		}
	}
	proven = true
	sub := c.SubscribeEvents(256)
	defer sub.Close()
	var events []Event
	var mediaBudget replyMediaBudget
	var fragments []string
	var hardFailure, softFailure *Event
	// Whether the hub said the turn is over. The deadline ends the collection
	// too, and that alone is a hub that never answered.
	hubFinished := false
	var settling *time.Timer
	var settled <-chan time.Time
	emptyStarted := false
	settleStarted := false
	schedule := func(delay time.Duration) {
		if settling != nil {
			settling.Stop()
		}
		settling = time.NewTimer(max(delay, 0))
		settled = settling.C
	}
	defer func() {
		if settling != nil {
			settling.Stop()
		}
	}()
	finish := func() (Reply, error) {
		if err := collecting.Err(); err == context.Canceled {
			return Reply{}, fmt.Errorf("%w: %w", ErrTimeout, err)
		}
		if err := sub.Err(); err != nil {
			return Reply{}, subscriptionError(err)
		}
		failure := hardFailure
		if failure == nil && len(fragments) == 0 {
			failure = softFailure
		}
		if failure != nil && len(fragments) == 0 {
			// Typed, and still errors.Is(err, ErrRuntime): a refusal, a
			// question the hub has nothing for, and a fault need three
			// different sentences.
			return Reply{}, failureError(*failure)
		}
		if len(fragments) == 0 {
			deadline := collecting.Err()
			switch {
			case hubFinished && deadline != nil:
				// The deadline passed while late speech was still awaited.
				return Reply{}, fmt.Errorf("%w: %w", ErrNoReply, deadline)
			case hubFinished:
				return Reply{}, ErrNoReply
			case deadline != nil:
				return Reply{}, fmt.Errorf("%w: %w", ErrTimeout, deadline)
			}
			return Reply{}, fmt.Errorf("%w: hub did not finish the turn", ErrTimeout)
		}
		sessionID := SessionIDFromContext(eventContext)
		for _, event := range events {
			if id := event.SessionID(); strings.TrimSpace(id) != "" {
				sessionID = id
				break
			}
		}
		return Reply{Text: strings.Join(fragments, " "), Utterances: fragments, Handled: failure == nil, OK: failure == nil, SessionID: sessionID, RequestID: requestID, Events: events, DroppedMedia: mediaBudget.dropped, FailureEvent: failure}, nil
	}
	accept := func(event Event) bool {
		if event.Name == EventPolicyDenied {
			// The one reply the hub cannot correlate. A denial carries no
			// request id, only the type it refused, and dropping it here
			// turned a refusal the hub made at once into a full timeout:
			// "your hub did not answer in time", about a question it had
			// refused and explained.
			asks, queries, sends := c.utterancesInFlight()
			if !refusalBelongsToAsk(event.RequestID(), requestID, stringValue(event.Data["denied_type"]), asks, queries, sends) {
				return false
			}
		} else if event.RequestID() != requestID {
			return false
		}
		if event.Name == "thalovant.runtime.waiting" {
			if implicit && cancelGrace == nil && admitted.Load() && len(events) == 0 && event.Context["thalovant_interim"] == true && collecting.Err() == nil {
				if deadline, ok := ctx.Deadline(); ok && time.Now().Before(deadline) {
					acknowledged.Store(true)
					collecting, cancelGrace = context.WithDeadline(parent, deadline.Add(45*time.Second))
					watching = time.NewTicker(250 * time.Millisecond)
					monitor = watching.C
				}
			}
			return false
		}
		if !mediaBudget.accept(event) {
			return false
		}
		events = append(events, event)
		switch event.Name {
		case EventSpeak, EventOvosUtteranceSpeak:
			appendFragment(&fragments, event.Text())
			if !settleStarted && len(fragments) > 0 {
				settleStarted = true
				schedule(settleWait)
			}
		case EventPolicyDenied, EventQueryTimeout:
			hardFailure = &event
			return true
		case EventIntentUnmatched, EventIntentFailure:
			softFailure = &event
			if !emptyStarted && !settleStarted {
				emptyStarted = true
				schedule(emptyWait)
			}
		case EventUtteranceHandled:
			hubFinished = true
			// The end of the turn is the one place a hub states what the
			// conversation now is, and it keeps none of it for a named session.
			// Both ids in one call: the id the request used, which a
			// satellite reuses, and the one the hub answered with, which is
			// what Reply.SessionID hands an ordinary caller. Filed separately
			// they aged and were evicted separately, and with the store full
			// storing the second could evict the first -- leaving the next Ask
			// with the request id and no carry.
			keys := []string{askSessionID}
			// Trimmed only to test emptiness: a hub answering with whitespace
			// has told us nothing, and " " as an alias is a key unrelated
			// conversations would share -- merging their carried state. The
			// raw value is what a caller would send back, so when it does say
			// something that is the key.
			if answeredWith := event.SessionID(); strings.TrimSpace(answeredWith) != "" && answeredWith != askSessionID {
				keys = append(keys, answeredWith)
			}
			c.rememberConversation(keys, event.Context)
			if !emptyStarted && !settleStarted {
				emptyStarted = true
				schedule(emptyWait)
			}
		}
		return false
	}
	// The collector remains active while an admitted send retires. runOwned
	// retains transport ownership even when this caller has already finished.
	sendResult := make(chan error, 1)
	go func() {
		for {
			if wait != nil {
				if wait.expired() || stopped() {
					sendResult <- errQuestionLate()
					return
				}
				send.writeBy(wait.sendBy)
			}
			admitted.Store(true)
			err := c.emit(sending, EventRecognizerLoopUtterance, UtterancePayload(prompt, lang), eventContext)
			// Only a send that wrote nothing is tried again.
			if err == nil || acknowledged.Load() || !isNotSent(err) {
				sendResult <- err
				return
			}
			send.queue()
			admitted.Store(false)
			if err = reach(err); err != nil {
				sendResult <- err
				return
			}
		}
	}()
	drain := func() error {
		// Snapshot the backlog so a continuing producer cannot postpone a
		// deadline indefinitely. Stop at the first hard terminal event.
		for queued := len(sub.C); queued > 0; queued-- {
			select {
			case event, open := <-sub.C:
				if !open {
					return subscriptionError(sub.Err())
				}
				if accept(event) {
					return nil
				}
			default:
				return nil
			}
		}
		return nil
	}
	for {
		select {
		case <-monitor:
			if len(events) == 0 && (stopped() || !c.Transport.Healthcheck().Connected) {
				if err := drain(); err != nil {
					return Reply{}, err
				}
				if len(events) == 0 {
					return Reply{}, fmt.Errorf("%w: hub disconnected while the question was queued", ErrConnection)
				}
				return finish()
			}
		case <-collecting.Done():
			if collecting.Err() == context.Canceled {
				return Reply{}, fmt.Errorf("%w: %w", ErrTimeout, collecting.Err())
			}
			if err := drain(); err != nil {
				return Reply{}, err
			}
			return finish()
		case err := <-sendResult:
			sendResult = nil
			if err != nil && !acknowledged.Load() {
				if collecting.Err() == context.Canceled {
					return Reply{}, err
				}
				if drainErr := drain(); drainErr != nil {
					return Reply{}, drainErr
				}
				if acknowledged.Load() && hardFailure == nil {
					continue
				}
				if hardFailure != nil || collecting.Err() == context.DeadlineExceeded {
					return finish()
				}
				return Reply{}, err
			}
		case <-settled:
			if err := drain(); err != nil {
				return Reply{}, err
			}
			return finish()
		case event, open := <-sub.C:
			if !open {
				return Reply{}, subscriptionError(sub.Err())
			}
			if accept(event) {
				return finish()
			}
		}
	}
}

func (c *Client) Query(ctx context.Context, text string, opts QueryOptions) (Reply, error) {
	prompt := strings.TrimSpace(text)
	if prompt == "" {
		return Reply{}, fmt.Errorf("query requires non-empty text")
	}
	transport, ok := c.Transport.(hiveMessageTransport)
	if !ok {
		return Reply{}, fmt.Errorf("%w: this transport does not support HiveMind query frames", ErrRuntime)
	}
	lang := opts.Lang
	if lang == "" {
		lang = "en-us"
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 12 * time.Second
	}
	requestID := opts.RequestID
	if requestID == "" {
		requestID = NewRequestID()
	}
	queryID := opts.QueryID
	if queryID == "" {
		queryID = requestID
	}
	releaseID, err := c.reserveReplyID(true, queryID)
	if err != nil {
		return Reply{}, err
	}
	defer releaseID()
	sessionID := opts.SessionID
	if sessionID == "" {
		sessionID = NewSessionID()
	}
	eventContext := ContextWithCorrelation(opts.Context, sessionID, c.Identity.SiteID, lang, requestID)
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := c.Connect(queryCtx); err != nil {
		return Reply{}, err
	}
	events := []Event{}
	var mediaBudget replyMediaBudget
	fragments := []string{}
	var failure, softFailure *Event
	sub := subscribeHiveMessages(transport, 256)
	defer sub.Close()
	messages := sub.C
	inner := HiveMessage{
		MsgType: "bus",
		Payload: map[string]any{
			"type":    EventRecognizerLoopUtterance,
			"data":    UtterancePayload(prompt, lang),
			"context": eventContext,
		},
		Metadata: map[string]any{},
		Route:    []any{},
	}
	sendResult := make(chan error, 1)
	go func() {
		sendResult <- c.runOwned(queryCtx, true, func() error {
			return transport.SendHiveMessage(queryCtx, HiveMessage{
				MsgType:  "query",
				Payload:  hiveMessagePayload(inner),
				Metadata: map[string]any{"query_id": queryID},
				Route:    []any{},
			}, true)
		})
	}()
	finish := func() (Reply, error) {
		if err := queryCtx.Err(); err == context.Canceled {
			return Reply{}, fmt.Errorf("%w: %w", ErrTimeout, err)
		}
		if err := sub.Err(); err != nil {
			return Reply{}, subscriptionError(err)
		}
		if failure == nil && len(fragments) == 0 {
			failure = softFailure
		}
		if failure != nil && len(fragments) == 0 {
			return Reply{}, fmt.Errorf("%w: %s", ErrRuntime, failure.Name)
		}
		if len(fragments) == 0 {
			// finish runs only once accept saw a terminal frame, and the
			// failures were returned above: the hub sent hive.query.complete.
			// A deadline without one returns a plain ErrTimeout below.
			return Reply{}, ErrNoReply
		}
		replySessionID := SessionIDFromContext(eventContext)
		for _, event := range events {
			if id := event.SessionID(); strings.TrimSpace(id) != "" {
				replySessionID = id
				break
			}
		}
		return Reply{
			Text:         strings.Join(fragments, " "),
			Utterances:   fragments,
			Handled:      failure == nil,
			OK:           failure == nil,
			SessionID:    replySessionID,
			RequestID:    requestID,
			Events:       events,
			DroppedMedia: mediaBudget.dropped,
			FailureEvent: failure,
		}, nil
	}
	accept := func(message HiveMessage) bool {
		if queryIDFromHiveMessage(message) != queryID {
			return false
		}
		event, ok := eventFromQueryHiveMessage(message)
		if !ok {
			return false
		}
		if !mediaBudget.accept(event) {
			return false
		}
		events = append(events, event)
		if event.Name == "hive.query.complete" {
			return true
		}
		switch event.Name {
		case EventSpeak, EventOvosUtteranceSpeak:
			appendFragment(&fragments, event.Text())
		case EventIntentUnmatched, EventIntentFailure:
			softFailure = &event
		case EventPolicyDenied, EventQueryTimeout:
			failure = &event
			return true
		}
		return false
	}
	drain := func() (bool, error) {
		for queued := len(messages); queued > 0; queued-- {
			select {
			case message, open := <-messages:
				if !open {
					return false, subscriptionError(sub.Err())
				}
				if accept(message) {
					return true, nil
				}
			default:
				return false, nil
			}
		}
		return false, nil
	}
	for {
		select {
		case <-queryCtx.Done():
			if queryCtx.Err() != context.Canceled {
				if terminal, err := drain(); err != nil {
					return Reply{}, err
				} else if terminal {
					return finish()
				}
			}
			return Reply{}, fmt.Errorf("%w: %w", ErrTimeout, queryCtx.Err())
		case err := <-sendResult:
			sendResult = nil
			if err != nil {
				if queryCtx.Err() != context.Canceled {
					if terminal, drainErr := drain(); drainErr != nil {
						return Reply{}, drainErr
					} else if terminal {
						return finish()
					}
				}
				return Reply{}, err
			}
		case message, open := <-messages:
			if !open {
				return Reply{}, subscriptionError(sub.Err())
			}
			if accept(message) {
				return finish()
			}
		}
	}
}

type hiveMessageTransport interface {
	SendHiveMessage(ctx context.Context, message HiveMessage, encrypt bool) error
	HiveMessages() <-chan HiveMessage
}

func (c *Client) connectTimeout() time.Duration {
	if c.ConnectTimeout > 0 {
		return c.ConnectTimeout
	}
	return 6 * time.Second
}

func (c *Client) Conversation(opts ConversationOptions) Conversation {
	if opts.SessionID == "" {
		opts.SessionID = NewSessionID()
	}
	if opts.Lang == "" {
		opts.Lang = "en-us"
	}
	return Conversation{Client: c, Options: opts}
}

type RequestOptions struct {
	Timeout   time.Duration
	Lang      string
	Context   Context
	SessionID string
	RequestID string
}

type QueryOptions struct {
	Timeout   time.Duration
	Lang      string
	Context   Context
	SessionID string
	RequestID string
	QueryID   string
}

type ActionOptions struct {
	Title     string
	Lang      string
	Context   Context
	SessionID string
	RequestID string
}

type CodeOptions struct {
	Kind      string
	Label     string
	Lang      string
	Context   Context
	SessionID string
	RequestID string
}

type ConversationOptions struct {
	SessionID string
	Lang      string
	Context   Context
}

type Conversation struct {
	Client  *Client
	Options ConversationOptions
}

func (c Conversation) Ask(ctx context.Context, text string, opts RequestOptions) (Reply, error) {
	opts.SessionID = c.Options.SessionID
	if opts.Lang == "" {
		opts.Lang = c.Options.Lang
	}
	opts.Context = MergeContext(c.Options.Context, opts.Context)
	return c.Client.Ask(ctx, text, opts)
}

func (c Conversation) Query(ctx context.Context, text string, opts QueryOptions) (Reply, error) {
	opts.SessionID = c.Options.SessionID
	if opts.Lang == "" {
		opts.Lang = c.Options.Lang
	}
	opts.Context = MergeContext(c.Options.Context, opts.Context)
	return c.Client.Query(ctx, text, opts)
}

func (c Conversation) SendUtterance(ctx context.Context, text string, opts RequestOptions) error {
	opts.SessionID = c.Options.SessionID
	if opts.Lang == "" {
		opts.Lang = c.Options.Lang
	}
	opts.Context = MergeContext(c.Options.Context, opts.Context)
	return c.Client.SendUtterance(ctx, text, opts)
}

func (c Conversation) SendAction(ctx context.Context, payload string, opts ActionOptions) error {
	opts.SessionID = c.Options.SessionID
	if opts.Lang == "" {
		opts.Lang = c.Options.Lang
	}
	opts.Context = MergeContext(c.Options.Context, opts.Context)
	return c.Client.SendAction(ctx, payload, opts)
}

func (c Conversation) SendCode(ctx context.Context, value string, opts CodeOptions) error {
	opts.SessionID = c.Options.SessionID
	if opts.Lang == "" {
		opts.Lang = c.Options.Lang
	}
	opts.Context = MergeContext(c.Options.Context, opts.Context)
	return c.Client.SendCode(ctx, value, opts)
}

func hiveMessagePayload(message HiveMessage) map[string]any {
	raw, err := json.Marshal(message)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func queryIDFromHiveMessage(message HiveMessage) string {
	for _, key := range []string{"query_id", "queryId"} {
		if value, ok := message.Metadata[key].(string); ok {
			return value
		}
	}
	return ""
}

func eventFromQueryHiveMessage(message HiveMessage) (Event, bool) {
	payload, ok := busPayloadFromHivePayload(message.Payload)
	if !ok {
		return Event{}, false
	}
	return Event{
		Name:    fmt.Sprint(payload["type"]),
		Data:    mapValue(payload["data"]),
		Context: mapValue(payload["context"]),
		Raw:     message,
	}, true
}

func busPayloadFromHivePayload(payload map[string]any) (map[string]any, bool) {
	if eventType, ok := payload["type"].(string); ok {
		return map[string]any{
			"type":    eventType,
			"data":    mapValue(payload["data"]),
			"context": mapValue(payload["context"]),
		}, true
	}
	if inner, ok := payload["payload"].(map[string]any); ok {
		return busPayloadFromHivePayload(inner)
	}
	return nil, false
}

func appendFragment(fragments *[]string, text string) {
	normalized := strings.Join(strings.Fields(text), " ")
	if normalized == "" {
		return
	}
	if len(*fragments) == 0 || (*fragments)[len(*fragments)-1] != normalized {
		*fragments = append(*fragments, normalized)
	}
}
