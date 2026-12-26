package thalovant

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"
)

// Tells when this computer has moved: it slept, or its network changed. A link
// does not survive either, but no word of that comes through: it looks up until
// a question sent on it goes unanswered, or TCP gives it up minutes later.

// lookEvery is how often to look.
const lookEvery = 2 * time.Second

// sleptAfter is how long a look takes, by the clock on the wall, for it to have
// been a sleep.
const sleptAfter = 20 * time.Second

// addresses are those this computer goes out from, for IPv4 and IPv6.
type addresses struct{ v4, v6 netip.Addr }

// moves watches for a sleep and for another network, for one Run.
type moves struct {
	look  func() addresses
	clock func() time.Time
	every time.Duration
	// told has a value once a look has seen a move nobody has asked about.
	told chan struct{}

	mu   sync.Mutex
	here addresses
	// since is when the look under way began.
	since   time.Time
	pending bool
}

func newMoves() *moves {
	return &moves{look: ownAddresses, clock: time.Now, every: lookEvery, told: make(chan struct{}, 1)}
}

// keepLooking looks until ctx ends, whatever Run is waiting for meanwhile: a
// dial may take longer than sleptAfter, and only a look that did was a sleep.
func (m *moves) keepLooking(ctx context.Context) {
	look := time.NewTicker(m.every)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-look.C:
			m.mu.Lock()
			if m.next() {
				select {
				case m.told <- struct{}{}:
				default:
				}
			}
			m.mu.Unlock()
		}
	}
}

// settle makes a move, from here on, one away from the network of this moment.
func (m *moves) settle() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next()
	m.pending = false
}

// moved reports whether the computer slept or changed network since this was
// last asked. It is asked each time a wait ends: after a sleep every timer is
// due at once, so another one can end the wait before the look does.
func (m *moves) moved() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	moved := m.next()
	m.pending = false
	return moved
}

// next ends the look under way and starts another one. It reports whether there
// was a move, in this look or in one that is still pending.
func (m *moves) next() bool {
	// Read before the look: a sleep while it looks then counts in the next one.
	before, now := m.here, m.wall()
	slept := now.Sub(m.since) > sleptAfter
	m.here, m.since = m.look(), now
	m.pending = m.pending || slept || m.here != before
	return m.pending
}

// wall is the time without its monotonic reading, which can stop during a sleep.
func (m *moves) wall() time.Time { return m.clock().Round(0) }

// ownAddresses looks up this computer's addresses: another one means another
// network. Nothing is sent, for a UDP socket only looks up its way out, towards
// addresses kept for documentation. A failure is no address.
func ownAddresses() addresses {
	return addresses{v4: ownAddress("udp4", "192.0.2.1:9"), v6: ownAddress("udp6", "[2001:db8::1]:9")}
}

func ownAddress(network, far string) netip.Addr {
	conn, err := net.Dial(network, far)
	if err != nil {
		return netip.Addr{}
	}
	defer conn.Close()
	if own, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return own.AddrPort().Addr()
	}
	return netip.Addr{}
}
