package thalovant

import (
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// The ping of the Python SDK (WSS_HEARTBEAT_SECONDS): after pingAfter with
// nothing heard from the hub it is asked for a sign of life, and after
// pingWait without one the link is over. Anything the hub sends is one.
const (
	pingAfter = 20 * time.Second
	pingWait  = 10 * time.Second
)

var errHubSilent = fmt.Errorf("%w: the hub stopped answering", ErrConnection)

// heardConn knows when bytes last came from the hub, and since when its reader
// has been waiting for more. A reader that is busy, with an application that
// is slow to take events, says nothing about the hub.
type heardConn struct {
	net.Conn

	mu   sync.Mutex
	last time.Time
	// times is how often bytes came: an answer can come within the same tick
	// of the clock as the question, on Windows above all.
	times   uint64
	waiting time.Time
}

func (c *heardConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	c.waiting = time.Now()
	c.mu.Unlock()
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.waiting = time.Time{}
	if n > 0 {
		c.last = time.Now()
		c.times++
	}
	c.mu.Unlock()
	return n, err
}

func (c *heardConn) lastHeard() (time.Time, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last, c.times
}

// answered reports whether bytes came since times; if not, for how much of
// wait after asked the reader has still to listen before that is an answer too.
func (c *heardConn) answered(times uint64, asked time.Time, wait time.Duration) (bool, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.times != times {
		return true, 0
	}
	if c.waiting.IsZero() {
		return false, wait
	}
	if c.waiting.After(asked) {
		asked = c.waiting
	}
	return false, wait - time.Since(asked)
}

// keepAsking pings the hub whenever it has been silent for after, and returns
// true once it has not answered for wait; false when over is closed first.
func keepAsking(conn *websocket.Conn, heard *heardConn, after, wait time.Duration, over <-chan struct{}) bool {
	pause := func(d time.Duration) bool {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-over:
			return false
		case <-timer.C:
			return true
		}
	}
	for {
		last, times := heard.lastHeard()
		if left := after - time.Since(last); left > 0 {
			if !pause(left) {
				return false
			}
			continue
		}
		asked := time.Now()
		// May go out beside a message. One that cannot be written gets no
		// answer, which is what counts.
		_ = conn.WriteControl(websocket.PingMessage, nil, asked.Add(wait))
		for {
			answered, left := heard.answered(times, asked, wait)
			if answered {
				break
			}
			if left <= 0 {
				return true
			}
			if !pause(left) {
				return false
			}
		}
	}
}
