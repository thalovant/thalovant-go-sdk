package thalovant

import (
	"net"
	"net/netip"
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

// moves watches for a sleep and for another network, for one Run. It is not
// safe for concurrent use.
type moves struct {
	look  func() addresses
	clock func() time.Time
	every time.Duration
	here  addresses
	// since is when the look under way began.
	since time.Time
}

func newMoves() *moves {
	return &moves{look: ownAddresses, clock: time.Now, every: lookEvery}
}

// settle makes a move, from here on, one away from the network of this moment.
func (m *moves) settle() { m.begin() }

// begin starts a look, and reports whether the network is another one than at
// the look before.
func (m *moves) begin() bool {
	before := m.here
	m.here, m.since = m.look(), m.wall()
	return m.here != before
}

// moved ends the look under way, reports whether the computer slept or changed
// network meanwhile, and starts the next one. It is asked each time a wait ends:
// after a sleep every timer is due at once, so another one can end the wait
// before the look does.
func (m *moves) moved() bool {
	slept := m.wall().Sub(m.since) > sleptAfter
	return m.begin() || slept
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
