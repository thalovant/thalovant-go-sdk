package thalovant

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// A send that returns means the hub holds the session.
//
// In an XX handshake this client's static key travels in the last message.
// The client writes it, has its transport keys and can send; nothing comes
// back. A hub that accepts the key says nothing, and a hub that refuses it
// closes the connection. So "handshake complete" after XX means "I wrote my
// last message", and a frame written in that gap is lost when the hub closes.
//
// A fire-and-forget send therefore writes its frame once and then waits for
// the first of: a sign that the hub holds the session, or the end of the
// connection. The signs are a KK handshake (the hub could only answer it with
// this client's pinned key), a frame from the hub that decrypted under the
// session's keys, and the connection still open DefaultHubSettle after the
// handshake. On a link that already has a sign there is no wait.

// hubSettleLimit is the longest a send or a health check waits for the hub's
// word on a link. The settle window is much shorter; this bounds the wait
// when the goroutine reading the socket is kept from running.
const hubSettleLimit = 5 * time.Second

// settleConfirm is how long the reader looks at the socket once more after
// the settle window has ended, before it calls the link quiet.
const settleConfirm = 25 * time.Millisecond

// hubLink is what one connection to the hub came to: the hub is known to hold
// the session, or the connection ended first. There is one per connection, so
// a send that took its link before writing reads that link's verdict even
// after a close or a redial has moved the transport on.
type hubLink struct {
	// settled is closed by the first of the two: a sign that the hub holds
	// the session, or the end of the connection.
	settled chan struct{}

	mu   sync.Mutex
	done bool
	held bool
	err  error
}

func newHubLink() *hubLink { return &hubLink{settled: make(chan struct{})} }

// hold records a sign that the hub holds the session. The first verdict
// stands: it does nothing on a link that has ended.
func (l *hubLink) hold() { l.settle(true, nil) }

// end records that the connection ended before the hub was known to hold the
// session. err is why -- the hub's refusal, or a drop -- and nil when this
// side closed the connection with nothing heard from the hub. The first
// verdict stands: a refusal already read is not replaced by a later close.
func (l *hubLink) end(err error) { l.settle(false, err) }

func (l *hubLink) settle(held bool, err error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		return
	}
	l.done, l.held, l.err = true, held, err
	close(l.settled)
}

// verdict is the link's standing now: whether it is settled, and if so
// whether the hub holds the session, or else how the connection ended.
func (l *hubLink) verdict() (settled, held bool, err error) {
	if l == nil {
		return false, false, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.done, l.held, l.err
}

// refusal is the hub's refusal of this link (ErrHubRefused, with
// *ClientKeyRejectedError when it was this client's key), and nil for a link
// that is undecided, held, dropped or closed on this side.
func (l *hubLink) refusal() error {
	if settled, held, err := l.verdict(); settled && !held && errors.Is(err, ErrHubRefused) {
		return err
	}
	return nil
}

// wait returns once the link is settled, and reports false when ctx ended or
// limit passed first. Running out of time is never the hub's acceptance.
func (l *hubLink) wait(ctx context.Context, limit time.Duration) bool {
	if l == nil {
		return false
	}
	select {
	case <-l.settled:
		return true
	default:
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-l.settled:
	case <-ctx.Done():
	case <-timer.C:
	}
	select {
	case <-l.settled:
		return true
	default:
		return false
	}
}

// sentLink is where a transport that can tell leaves the link a frame goes
// out on, taken together with the connection it writes to and before the
// write. It stays empty for a transport that cannot tell.
type sentLink struct{ link atomic.Pointer[hubLink] }

type sentLinkKey struct{}

func withSentLink(ctx context.Context) (context.Context, *sentLink) {
	sent := &sentLink{}
	return context.WithValue(ctx, sentLinkKey{}, sent), sent
}

// noteSentLink records link as the one this send goes out on, when the send
// asked.
func noteSentLink(ctx context.Context, link *hubLink) {
	if sent, ok := ctx.Value(sentLinkKey{}).(*sentLink); ok && link != nil {
		sent.link.Store(link)
	}
}

// linkWatcher is a transport that keeps a verdict per connection. HTTP
// polling does not need one: the hub answers every request, so a send to a
// refused session fails on its own. MQTT and a caller's own transport have no
// close to read, and can tell nothing more than before.
type linkWatcher interface {
	// currentLink is the link of the transport's latest connection, nil
	// before the first one.
	currentLink() *hubLink
}

// publish writes one fire-and-forget frame and returns nil only once the hub
// is known to hold the session the frame went out on. The frame is written
// once: a link that closes during the wait is never written to again, since
// the hub may have taken the frame.
func (c *Client) publish(ctx context.Context, cleanupOnError bool, write func(context.Context) error) error {
	closes := c.closes.Load()
	sending, sent := withSentLink(ctx)
	err := c.runOwned(sending, cleanupOnError, func() error { return write(sending) })
	return c.confirmSent(ctx, sent.link.Load(), closes, err)
}

// confirmSent turns the outcome of a write into the outcome of the send.
// link is the one the frame went out on, nil for a transport that cannot
// tell; closes is the count of the caller's own Close calls from before the
// write.
func (c *Client) confirmSent(ctx context.Context, link *hubLink, closes uint64, writeErr error) error {
	if link == nil {
		return writeErr
	}
	if writeErr != nil {
		// The close won the race and the write failed, or never began: why the
		// link stopped says more than "not connected".
		if refusal := link.refusal(); refusal != nil {
			return refusal
		}
		return writeErr
	}
	if !link.wait(ctx, hubSettleLimit) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: the message was written, but the wait to learn whether the hub kept the connection was cut short: %w", ErrTimeout, err)
		}
		return fmt.Errorf("%w: the message was written, but the hub did not show within %s that it kept the connection", ErrTimeout, hubSettleLimit)
	}
	_, held, err := link.verdict()
	switch {
	case held:
		return nil
	case err != nil:
		// How the link ended stands, whoever is closing the client meanwhile:
		// the hub's refusal, or a drop the reader had already read.
		return err
	case c.closes.Load() != closes:
		// The link was closed on this side, by the caller, with no word from
		// the hub: the frame was written, and the caller ended it.
		return nil
	}
	return fmt.Errorf("%w: the connection was closed on this side before the hub was known to hold the session; the message may not have arrived", ErrConnection)
}

// HealthcheckContext is Healthcheck with the caller's context and the hub's
// refusal as an error.
//
// Over a WebSocket link opened with an XX handshake, the hub accepts this
// client's key by saying nothing and refuses it by closing. So on a link
// that has just opened this waits, at most until DefaultHubSettle after the
// handshake, for the first of: a frame from the hub, the link still open
// when the window ends, or the close. On any other link it does not wait.
//
// The error is non-nil only when the hub refused the link: it matches
// ErrHubRefused, and ErrClientKeyRejected (a *ClientKeyRejectedError) when it
// was this client's key. The health then reads not connected, with the
// refusal as LastError. A program that polls should stop on it: the hub will
// refuse the next connection too. Any other closed link is a health that
// reads not connected and a nil error.
//
// A link that is up while the hub's word on it could not be had -- ctx ended
// during the wait, or the link was replaced under the check -- is reported
// with HandshakeComplete false and "not confirmed" in LastError.
func (c *Client) HealthcheckContext(ctx context.Context) (TransportHealth, error) {
	watcher, ok := c.Transport.(linkWatcher)
	if !ok {
		return c.Transport.Healthcheck(), nil
	}
	link := watcher.currentLink()
	if link == nil {
		// Never dialled, or a transport of the caller's built around this
		// one: its own health is all there is.
		return c.Transport.Healthcheck(), nil
	}
	if health := c.Transport.Healthcheck(); health.Connected && health.HandshakeComplete {
		link.wait(ctx, hubSettleLimit)
	}
	// The health first, the link after, and the verdict of that link: a
	// connection dialled under this check is judged by its own verdict, not
	// by the one the check waited on.
	health := c.Transport.Healthcheck()
	current := watcher.currentLink()
	if refusal := current.refusal(); refusal != nil {
		health.Connected, health.HandshakeComplete, health.TransportAlive = false, false, false
		health.LastError = refusal.Error()
		return health, refusal
	}
	if health.Connected && health.HandshakeComplete {
		if settled, held, _ := current.verdict(); !settled || !held {
			health.HandshakeComplete = false
			health.LastError = "not confirmed: the hub has not yet shown that it keeps this connection"
		}
	}
	return health, nil
}

// settleConn sits under the WebSocket reader so that the goroutine reading
// the socket is the one that says the settle window ended quietly.
//
// A timer on another goroutine cannot say it. When the reader has not run for
// a while, the hub's close can be in the socket, in time, while a timer that
// looks at a "connected" flag only the reader clears sees an open link. Here
// the reader waits for bytes with a read deadline at the window's end, and
// after the deadline reads once more: only a read that finds nothing after
// the window has ended calls the link quiet. Bytes that were there are handed
// up first, and a close among them ends the link before quiet is ever called.
//
// Silence is not required. A hub that pings would never leave the socket
// silent for long. A read made after the window that emptied the socket has
// handed up all that arrived in time; when the reader comes back for more, it
// has been through those bytes and the link is still open.
//
// The deadlines are set on the connection under gorilla's, which never sees
// them: a read that timed out there would break the WebSocket.
type settleConn struct {
	net.Conn
	heard *heardConn

	mu    sync.Mutex
	until time.Time
	quiet func()

	// timed is whether a read deadline of ours is set; emptied is whether a
	// read begun after the window took all the socket had. Only the reading
	// goroutine touches them.
	timed, emptied bool
}

// watch asks the reader to call quiet once it finds the socket silent after
// until.
func (c *settleConn) watch(until time.Time, quiet func()) {
	c.mu.Lock()
	c.until, c.quiet = until, quiet
	c.mu.Unlock()
}

// forget withdraws watch: the link is settled another way.
func (c *settleConn) forget() {
	c.mu.Lock()
	c.quiet = nil
	c.mu.Unlock()
}

func (c *settleConn) Read(p []byte) (int, error) {
	lookingAgain := false
	for {
		c.mu.Lock()
		until, quiet := c.until, c.quiet
		c.mu.Unlock()
		if quiet != nil && c.emptied {
			// The reader is back after bytes that were no close: all that was
			// in the socket when the window ended has had its turn.
			c.forget()
			quiet()
			quiet = nil
		}
		if quiet == nil {
			c.emptied = false
			if c.timed {
				c.timed = false
				_ = c.Conn.SetReadDeadline(time.Time{})
			}
			return c.Conn.Read(p)
		}
		deadline := until
		if now := time.Now(); lookingAgain || !now.Before(until) {
			// The window has ended. A deadline that is still ahead makes this
			// read try the socket before it waits, so bytes that arrived in
			// time are found however late the reader comes to them.
			lookingAgain = true
			deadline = now.Add(settleConfirm)
		}
		c.timed = true
		if err := c.Conn.SetReadDeadline(deadline); err != nil && !errors.Is(err, net.ErrClosed) {
			// A connection that keeps no deadlines cannot wake its reader. A
			// timer is the most that can be done for it; a close the reader
			// gets to first still ends the link.
			c.forget()
			time.AfterFunc(time.Until(until)+settleConfirm, quiet)
			continue
		}
		n, err := c.Conn.Read(p)
		var timeout net.Error
		if n > 0 || !errors.As(err, &timeout) || !timeout.Timeout() {
			// A read that filled p may have left bytes behind.
			c.emptied = lookingAgain && err == nil && n > 0 && n < len(p)
			return n, err
		}
		if !lookingAgain {
			continue
		}
		c.forget()
		quiet()
	}
}
