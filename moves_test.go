package thalovant

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/netip"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// HubSession.Run follows a sleep and a new network instead of waiting for the
// dead link to be noticed. The computer moves when the test says so.

const testLook = 20 * time.Millisecond

var elsewhere = addresses{v4: netip.MustParseAddr("198.51.100.7")}

// slowPolicy has no second step of the ladder within a test: only a move
// explains a new link.
func slowPolicy() HubSessionPolicy {
	return HubSessionPolicy{Retry: 30 * time.Second, RetryCeiling: 120 * time.Second, Probe: time.Minute, ProbeDown: time.Second}
}

// computer is one that moves, and sleeps, when the test says so.
type computer struct {
	mu    sync.Mutex
	place addresses
	wall  time.Time
	looks int
}

func (c *computer) moves(every time.Duration) *moves {
	return &moves{
		look: func() addresses {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.looks++
			return c.place
		},
		clock: func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.wall },
		every: every,
		told:  make(chan struct{}, 1),
	}
}
func (c *computer) goTo(place addresses)  { c.mu.Lock(); defer c.mu.Unlock(); c.place = place }
func (c *computer) sleep(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.wall = c.wall.Add(d) }
func (c *computer) looked() int           { c.mu.Lock(); defer c.mu.Unlock(); return c.looks }

// movingLink is a client whose questions wait for an answer, and whose close
// does what the test says.
type movingLink struct {
	linkFixture
	asking  chan string
	answers chan error
	closing func(context.Context) error
}

func (l *movingLink) AskWithOptions(_ context.Context, text string, _ AskOptions) (Reply, error) {
	l.asking <- text
	return Reply{Text: text}, <-l.answers
}

func (l *movingLink) Close(ctx context.Context) error {
	_ = l.linkFixture.Close(ctx)
	l.kill()
	l.mu.Lock()
	closing := l.closing
	l.mu.Unlock()
	if closing != nil {
		return closing(ctx)
	}
	return nil
}
func (l *movingLink) onClose(closing func(context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closing = closing
}
func (l *movingLink) closes() int { l.mu.Lock(); defer l.mu.Unlock(); return l.closed }

// movingSession is a session under Run on a computer the test moves.
type movingSession struct {
	*HubSession
	computer *computer
	mu       sync.Mutex
	built    []*movingLink
	tries    []time.Time
	ran      chan error
}

func runMoving(t *testing.T, every time.Duration, policy HubSessionPolicy, dial func(c *computer, attempt int) error) *movingSession {
	t.Helper()
	before := runtime.NumGoroutine()
	s := &movingSession{computer: &computer{wall: time.Unix(1_000_000, 0)}, ran: make(chan error, 1)}
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) {
		s.mu.Lock()
		s.tries = append(s.tries, time.Now())
		attempt := len(s.tries)
		s.mu.Unlock()
		if dial != nil {
			if err := dial(s.computer, attempt); err != nil {
				return nil, err
			}
		}
		link := &movingLink{asking: make(chan string, 4), answers: make(chan error)}
		s.mu.Lock()
		s.built = append(s.built, link)
		s.mu.Unlock()
		return link, nil
	}, policy, WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	s.HubSession = session
	watched := s.computer.moves(every)
	go func() { s.ran <- session.runWatching(context.Background(), watched) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := session.Close(ctx); err != nil {
			t.Error(err)
		}
		s.ended(t)
		// No goroutine outlives Run or Close.
		waitFor(t, func() bool { return runtime.NumGoroutine() <= before })
	})
	return s
}

// ended waits for Run to return, however often it is asked.
func (s *movingSession) ended(t *testing.T) {
	t.Helper()
	select {
	case err := <-s.ran:
		if err != nil {
			t.Errorf("Run returned %v", err)
		}
		s.ran <- nil
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}
func (s *movingSession) links() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.built) }
func (s *movingSession) link(i int) *movingLink {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.built[i]
}
func (s *movingSession) tried() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.tries...)
}

// up waits for the nth link, and then a while for no other one.
func (s *movingSession) up(t *testing.T, n int) {
	t.Helper()
	waitFor(t, func() bool { return s.links() == n && s.Connected() })
	time.Sleep(5 * testLook)
	if got := s.links(); got != n {
		t.Fatalf("%d links, want %d", got, n)
	}
}

// ask asks in the background and returns once the link has the question.
func (s *movingSession) ask(t *testing.T, link *movingLink, text string) <-chan error {
	t.Helper()
	asked := make(chan error, 1)
	go func() {
		_, err := s.Ask(context.Background(), text, askWithin(30*time.Second))
		asked <- err
	}()
	if got := <-link.asking; got != text {
		t.Fatalf("the link was asked %q, want %q", got, text)
	}
	return asked
}

func TestALinkTheComputerMovedAwayFromIsReplacedOnce(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	var mu sync.Mutex
	var states []bool
	s.OnStateChange(func(up bool) { mu.Lock(); states = append(states, up); mu.Unlock() })
	s.computer.goTo(elsewhere)
	s.up(t, 2)
	if closes := s.link(0).closes(); closes != 1 {
		t.Fatalf("the old client was closed %d times", closes)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(states, []bool{false, true}) {
		t.Fatalf("states = %v", states)
	}
}

func TestASleepIsAMoveOnTheSameNetwork(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	s.computer.sleep(time.Hour)
	s.up(t, 2)
}

// After a sleep every timer is due at once: the one that comes first must not
// hide the others.
func TestASleepIsSeenWhenAnotherTimerEndsTheWaitFirst(t *testing.T) {
	// The looks would end long after the others.
	const never = time.Hour
	t.Run("the link is found dead", func(t *testing.T) {
		s := runMoving(t, never, slowPolicy(), nil)
		s.up(t, 1)
		closing := make(chan struct{})
		t.Cleanup(func() { close(closing) })
		s.link(0).onClose(func(context.Context) error { <-closing; return nil })
		s.computer.sleep(time.Hour)
		s.link(0).kill()
		// Known for a move, for the close holds nothing up.
		s.up(t, 2)
	})
	t.Run("the retry is due", func(t *testing.T) {
		policy := slowPolicy()
		policy.Retry = 200 * time.Millisecond
		s := runMoving(t, never, policy, func(*computer, int) error { return ErrConnection })
		waitFor(t, func() bool { return len(s.tried()) == 2 })
		s.computer.sleep(time.Hour) // during the wait of 400 ms
		waitFor(t, func() bool { return len(s.tried()) == 4 })
		tries := s.tried()
		if step := tries[3].Sub(tries[2]); step >= 390*time.Millisecond {
			t.Fatalf("the ladder went on after the sleep: %v", step)
		}
	})
}

func TestAMoveDoesNotTakeTheLinkFromUnderAQuestion(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	link := s.link(0)
	asked := s.ask(t, link, "one")
	s.computer.goTo(elsewhere)
	time.Sleep(5 * testLook)
	if s.links() != 1 || link.closes() != 0 || !s.Connected() {
		t.Fatal("the link was taken from under a question")
	}
	link.answers <- nil
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	s.up(t, 2)
	if link.closes() != 1 {
		t.Fatal("the old client is not closed")
	}
}

func TestALinkAQuestionReplacedAfterTheMoveIsKept(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	old := s.link(0)
	lost := s.ask(t, old, "one")
	s.computer.goTo(elsewhere)
	time.Sleep(5 * testLook)
	old.answers <- ErrConnection
	if err := <-lost; !errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	s.up(t, 2)
	if s.link(1).closes() != 0 {
		t.Fatal("the new link was replaced too")
	}
}

func TestAReplyGoesOutWhileAQuestionWaits(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	link := s.link(0)
	asked := s.ask(t, link, "one")
	// The hub may need this very reply to answer the question.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	event := Event{Name: "ask", Context: Context{"source": "skill"}}
	if err := s.Reply(ctx, event, "ask.response", Data{}, nil); err != nil {
		t.Fatal(err)
	}
	link.mu.Lock()
	sent := len(link.emitted)
	link.mu.Unlock()
	if sent != 1 {
		t.Fatalf("%d replies were sent", sent)
	}
	link.answers <- nil
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
}

// failingLink cannot send, and answers questions all the same.
type failingLink struct{ movingLink }

func (l *failingLink) Emit(context.Context, string, Data, Context) error { return ErrConnection }

func TestAReplyThatFailsLeavesTheLinkToTheQuestion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	link := &failingLink{movingLink{asking: make(chan string, 1), answers: make(chan error)}}
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) { return link, nil }, slowPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(ctx)
	asked := (&movingSession{HubSession: session}).ask(t, &link.movingLink, "one")
	event := Event{Name: "ask", Context: Context{}}
	if err := session.Reply(ctx, event, "ask.response", nil, nil); !errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	if !session.Held() || link.closes() != 0 {
		t.Fatal("the reply took the link from under the question")
	}
	link.answers <- nil
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	// With no question under way it does drop the link, as any other send.
	if err := session.Reply(ctx, event, "ask.response", nil, nil); !errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	if session.Held() || link.closes() != 1 {
		t.Fatal("a link that cannot send is kept")
	}
}

// heldLink holds each send until the test lets it go.
type heldLink struct {
	movingLink
	sending chan string
	release chan struct{}
}

func (l *heldLink) Emit(_ context.Context, eventType string, _ Data, _ Context) error {
	l.sending <- eventType
	<-l.release
	return nil
}

func TestAReplyOvertakesAQuestionAndNothingElse(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	link := &heldLink{
		movingLink: movingLink{asking: make(chan string, 1), answers: make(chan error)},
		sending:    make(chan string, 4), release: make(chan struct{}),
	}
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) { return link, nil }, slowPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(ctx)
	results := make(chan error, 4)
	event := Event{Name: "ask", Context: Context{}}
	next := func(want string) {
		t.Helper()
		select {
		case got := <-link.sending:
			if got != want {
				t.Fatalf("%q went out, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("%q never went out", want)
		}
	}
	alone := func() {
		t.Helper()
		time.Sleep(5 * testLook)
		if waiting := len(link.sending); waiting != 0 {
			t.Fatalf("%q went out beside another send", <-link.sending)
		}
	}
	go func() { results <- session.Emit(ctx, "event", nil, nil) }()
	next("event")
	go func() { results <- session.Reply(ctx, event, "first", nil, nil) }()
	alone()
	asked := make(chan error, 1)
	go func() { _, err := session.Ask(ctx, "one", askWithin(10*time.Second)); asked <- err }()
	time.Sleep(testLook)
	// Whichever has its turn next, the reply does not wait for the answer.
	link.release <- struct{}{}
	next("first")
	link.release <- struct{}{}
	<-link.asking
	go func() { results <- session.Reply(ctx, event, "second", nil, nil) }()
	next("second")
	go func() { results <- session.Reply(ctx, event, "third", nil, nil) }()
	alone()
	link.release <- struct{}{}
	next("third")
	link.release <- struct{}{}
	for range 4 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	link.answers <- nil
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
}

func TestAReplyBehindAQuestionStillInLineGoesOutBesideIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	link := &movingLink{asking: make(chan string, 2), answers: make(chan error)}
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) { return link, nil }, slowPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(ctx)
	// Some other call has the session, and the question is next in line.
	session.gate <- struct{}{}
	asked := make(chan error, 1)
	go func() { _, err := session.Ask(ctx, "one", askWithin(10*time.Second)); asked <- err }()
	time.Sleep(2 * testLook)
	replied := make(chan error, 1)
	go func() { replied <- session.Reply(ctx, Event{Name: "ask", Context: Context{}}, "answer", nil, nil) }()
	time.Sleep(2 * testLook)
	session.release()
	if err := <-replied; err != nil {
		t.Fatal(err)
	}
	link.answers <- nil
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
}

// overWSS is a session on a real client, with a question under way that the hub
// has read and does not answer. withdraw ends that question.
func overWSS(t *testing.T) (session *HubSession, hub *homeHub, withdraw func()) {
	t.Helper()
	hub = newHomeHub(t, nil, 0)
	session, err := NewHubSession(hub.connect(t), slowPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	asked := make(chan struct{})
	go func() { defer close(asked); _, _ = session.Ask(ctx, "one", askWithin(20*time.Second)) }()
	withdraw = func() { cancel(); <-asked }
	t.Cleanup(func() { withdraw(); _ = session.Close(context.Background()) })
	select {
	case <-hub.received:
	case <-ctx.Done():
		t.Fatal("the hub never read the question")
	}
	return session, hub, withdraw
}

func TestAReplyThatCannotBeEncodedLeavesTheQuestionsLink(t *testing.T) {
	session, hub, _ := overWSS(t)
	event := Event{Name: "ask", Context: Context{}}
	err := session.Reply(context.Background(), event, "ask.response", Data{"value": math.NaN()}, nil)
	var unsupported *json.UnsupportedValueError
	if !errors.As(err, &unsupported) {
		t.Fatalf("Reply = %v", err)
	}
	if !session.Connected() {
		t.Fatal("the reply took the link from under the question")
	}
	if err := session.Reply(context.Background(), event, "ask.response", Data{"value": 1}, nil); err != nil {
		t.Fatal(err)
	}
	if links := hub.accepted.Load(); links != 1 {
		t.Fatalf("%d links", links)
	}
}

func TestAReplyWhoseLinkAMoveClosedIsAnError(t *testing.T) {
	session, _, withdraw := overWSS(t)
	replied := make(chan error, 1)
	go func() {
		replied <- session.Reply(context.Background(), Event{Name: "ask", Context: Context{}}, "ask.response", nil, nil)
	}()
	// Written; the hub, which says nothing, may still refuse this new link.
	time.Sleep(5 * testLook)
	withdraw()
	c := &computer{}
	ran := make(chan error, 1)
	watched := c.moves(testLook)
	go func() { ran <- session.runWatching(context.Background(), watched) }()
	time.Sleep(testLook)
	c.goTo(elsewhere)
	if err := <-replied; !errors.Is(err, ErrConnection) {
		t.Fatalf("Reply = %v", err)
	}
	if err := errors.Join(session.Close(context.Background()), <-ran); err != nil {
		t.Fatal(err)
	}
}

func TestCloseEndsACallThatWaitsForItsTurn(t *testing.T) {
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) { return &movingLink{}, nil }, slowPolicy())
	if err != nil {
		t.Fatal(err)
	}
	session.gate <- struct{}{}
	ended := make(chan error, 2)
	go func() { ended <- session.Connect(context.Background()) }()
	go func() {
		ended <- session.Reply(context.Background(), Event{Name: "ask", Context: Context{}}, "answer", nil, nil)
	}()
	time.Sleep(testLook)
	ctx, cancel := context.WithTimeout(context.Background(), testLook)
	defer cancel()
	if err := session.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	// Run is one of them, and Close may be waiting for what Run has to end.
	for range 2 {
		select {
		case err := <-ended:
			if !errors.Is(err, ErrConnection) {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("it still waits")
		}
	}
	session.release()
}

func TestWithNoLinkAMoveDialsAtOnceFromTheFirstStep(t *testing.T) {
	policy := slowPolicy()
	policy.Retry = 200 * time.Millisecond
	s := runMoving(t, testLook, policy, func(*computer, int) error { return ErrConnection })
	// After 0, 0.2 and 0.6 s: the next step is 0.8 s.
	waitFor(t, func() bool { return len(s.tried()) == 3 })
	time.Sleep(3 * testLook)
	moved := time.Now()
	s.computer.goTo(elsewhere)
	waitFor(t, func() bool { return len(s.tried()) == 5 })
	tries := s.tried()
	if after := tries[3].Sub(moved); after < 0 || after > 200*time.Millisecond {
		t.Fatalf("dialled %v after the move", after)
	}
	if step := tries[4].Sub(tries[3]); step < 195*time.Millisecond || step >= 390*time.Millisecond {
		t.Fatalf("the next attempt came after %v", step)
	}
}

func TestAChangeWhileDiallingIsSeenOnceTheLinkIsUp(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), func(c *computer, attempt int) error {
		if attempt == 1 {
			c.goTo(elsewhere)
		}
		return nil
	})
	s.up(t, 2)
}

func TestASleepWhileDiallingIsSeen(t *testing.T) {
	t.Run("the link comes up", func(t *testing.T) {
		s := runMoving(t, testLook, slowPolicy(), func(c *computer, attempt int) error {
			if attempt == 1 {
				c.sleep(time.Hour)
			}
			return nil
		})
		s.up(t, 2)
	})
	t.Run("the dial fails", func(t *testing.T) {
		s := runMoving(t, testLook, slowPolicy(), func(c *computer, attempt int) error {
			if attempt > 1 {
				return nil
			}
			c.sleep(time.Hour)
			return ErrConnection
		})
		// At once, not after the first step of the ladder.
		s.up(t, 1)
		if tries := len(s.tried()); tries != 2 {
			t.Fatalf("%d attempts", tries)
		}
	})
}

func TestALongDialIsNotASleep(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), func(c *computer, _ int) error {
		// 26 seconds on a slow network, with the looks going on.
		for range 13 {
			looked := c.looked()
			c.sleep(2 * time.Second)
			for by := time.Now().Add(100 * testLook); c.looked() == looked; time.Sleep(time.Millisecond) {
				if time.Now().After(by) {
					return errors.New("nothing looks during the dial")
				}
			}
		}
		return nil
	})
	s.up(t, 1)
	if tries := len(s.tried()); tries != 1 {
		t.Fatalf("%d attempts", tries)
	}
}

func TestAMoveStartsTheLadderAfreshAndLeavesTheRefusalClock(t *testing.T) {
	supervisor := NewLinkSupervisor(DefaultHubSessionPolicy(), 0)
	at := func(seconds int64) time.Time { return time.Unix(seconds, 0) }
	for i, now := range []int64{0, 10, 30} {
		if wait := supervisor.After(LinkRefused, at(now)).Wait; wait != 10*time.Second<<i {
			t.Fatalf("step %d is %v", i, wait)
		}
	}
	supervisor.Moved()
	if wait := supervisor.After(LinkRefused, at(70)).Wait; wait != 10*time.Second {
		t.Fatalf("the step after a move is %v", wait)
	}
	if action := supervisor.After(LinkRefused, at(600)).Action; action != LinkGiveUp {
		t.Fatalf("after the grace: %v", action)
	}
}

func TestAnOldLinkThatDoesNotCloseHoldsUpNothing(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	old := s.link(0)
	// Its close is never answered: it ends with its context.
	old.onClose(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	moved := time.Now()
	s.computer.goTo(elsewhere)
	waitFor(t, func() bool { return s.links() == 2 && s.Connected() })
	if after := time.Since(moved); after > time.Second {
		t.Fatalf("the new link came %v after the move", after)
	}
	// It stays the session's own: Close tries again, and says when it fails.
	closing := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v", err)
	}
	s.ended(t)
	if took := time.Since(closing); took > time.Second {
		t.Fatalf("Close took %v", took)
	}
	old.onClose(nil)
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if first, second := old.closes(), s.link(1).closes(); first != 3 || second != 1 {
		t.Fatalf("closed %d and %d times", first, second)
	}
}

func TestCloseEndsRunBehindAQuestion(t *testing.T) {
	s := runMoving(t, testLook, slowPolicy(), nil)
	s.up(t, 1)
	link := s.link(0)
	asked := s.ask(t, link, "one")
	s.computer.goTo(elsewhere)
	time.Sleep(5 * testLook)
	closed := make(chan error, 1)
	go func() { closed <- s.Close(context.Background()) }()
	s.ended(t)
	looked := s.computer.looked()
	time.Sleep(5 * testLook)
	if s.computer.looked() != looked {
		t.Fatal("it still looks after Close")
	}
	link.answers <- nil
	if err := errors.Join(<-asked, <-closed); err != nil {
		t.Fatal(err)
	}
	if s.links() != 1 {
		t.Fatal("a closed session dialled again")
	}
}

func TestCloseEndsRunThatFoundItsLinkDeadUnderAQuestion(t *testing.T) {
	s := runMoving(t, time.Minute, slowPolicy(), nil)
	s.up(t, 1)
	link := s.link(0)
	asked := s.ask(t, link, "one")
	link.kill()
	time.Sleep(2 * hubLinkCheck) // Run now waits for the question, to drop the link
	closed := make(chan error, 1)
	go func() { closed <- s.Close(context.Background()) }()
	s.ended(t)
	link.answers <- nil
	if err := errors.Join(<-asked, <-closed); err != nil {
		t.Fatal(err)
	}
}

func TestCloseEndsAReplyThatWaitsBehindAnother(t *testing.T) {
	link := &heldLink{
		movingLink: movingLink{asking: make(chan string, 1), answers: make(chan error)},
		sending:    make(chan string, 2), release: make(chan struct{}),
	}
	session, err := NewHubSession(func(context.Context) (HubSessionClient, error) { return link, nil }, slowPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	asked := make(chan error, 1)
	go func() { _, err := session.Ask(ctx, "one", askWithin(30*time.Second)); asked <- err }()
	<-link.asking
	event := Event{Name: "ask", Context: Context{}}
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- session.Reply(ctx, event, "first", nil, nil) }()
	<-link.sending
	go func() { second <- session.Reply(ctx, event, "second", nil, nil) }()
	time.Sleep(5 * testLook)
	closed := make(chan error, 1)
	go func() { closed <- session.Close(ctx) }()
	select {
	case err := <-second:
		if !errors.Is(err, ErrConnection) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second reply still waits for the first")
	}
	link.release <- struct{}{}
	link.answers <- nil
	if err := errors.Join(<-first, <-asked, <-closed); err != nil {
		t.Fatal(err)
	}
}

func TestASleepDuringALookIsAMove(t *testing.T) {
	c := &computer{wall: time.Unix(1_000_000, 0)}
	m := c.moves(testLook)
	m.settle()
	look := m.look
	m.look = func() addresses { c.sleep(time.Hour); return look() }
	m.moved()
	m.look = look
	if !m.moved() || m.moved() {
		t.Fatal("the sleep is told once, by the look after it")
	}
}

func TestAnotherAddressIsAMoveAndIsToldOnce(t *testing.T) {
	c := &computer{wall: time.Now()} // with a monotonic reading, which must not count
	m := c.moves(testLook)
	m.settle()
	if m.moved() {
		t.Fatal("moved without a move")
	}
	c.goTo(elsewhere)
	if !m.moved() || m.moved() {
		t.Fatal("another address is one move")
	}
	c.sleep(sleptAfter)
	if m.moved() {
		t.Fatal("20 seconds are no sleep")
	}
	c.sleep(sleptAfter + time.Millisecond)
	if !m.moved() || m.moved() {
		t.Fatal("a sleep is one move")
	}
	c.goTo(addresses{})
	m.settle()
	if m.moved() {
		t.Fatal("a move before settle was told after it")
	}
}

func TestLookingUpTheWayOutNeverFails(t *testing.T) {
	if first, second := ownAddresses(), ownAddresses(); first != second {
		t.Fatalf("%v, then %v", first, second)
	}
	if got := ownAddress("udp4", "not an address"); got.IsValid() {
		t.Fatalf("a failure gave %v", got)
	}
	if got := ownAddress("udp4", "127.0.0.1:9"); got != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("towards this computer: %v", got)
	}
}

// silentProxy forwards TCP to a hub. silence leaves every open connection open
// and forwards nothing on it, as a network the computer has left does.
type silentProxy struct {
	net.Listener
	mu     sync.Mutex
	silent []*atomic.Bool
}

func newSilentProxy(t *testing.T, hub string) *silentProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &silentProxy{Listener: listener}
	var conns sync.WaitGroup
	over := make(chan struct{})
	t.Cleanup(func() { close(over); listener.Close(); conns.Wait() })
	conns.Go(func() {
		for {
			near, err := listener.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", hub)
			if err != nil {
				near.Close()
				continue
			}
			silent := &atomic.Bool{}
			p.mu.Lock()
			p.silent = append(p.silent, silent)
			p.mu.Unlock()
			forward := func(to, from net.Conn) {
				buffer := make([]byte, 32<<10)
				for {
					n, err := from.Read(buffer)
					if silent.Load() {
						if err == nil {
							continue
						}
						<-over // it does not even pass the end on
					}
					if n > 0 {
						_, _ = to.Write(buffer[:n])
					}
					if err != nil {
						to.Close()
						return
					}
				}
			}
			conns.Go(func() { forward(near, far) })
			conns.Go(func() { forward(far, near) })
			conns.Go(func() { <-over; near.Close(); far.Close() })
		}
	})
	return p
}

func (p *silentProxy) opened() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.silent) }
func (p *silentProxy) silence() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, silent := range p.silent {
		silent.Store(true)
	}
}

func TestARealLinkThatHasGoneSilentDoesNotHoldUpTheNewOne(t *testing.T) {
	hub := newHomeHub(t, nil, 0)
	proxy := newSilentProxy(t, strings.TrimPrefix(hub.server.URL, "http://"))
	hub.identity.DefaultMaster = "ws://" + proxy.Addr().String()
	hub.identity.DataPlaneEndpoints.WSS = hub.identity.DefaultMaster
	session, err := NewHubSession(hub.connect(t), slowPolicy(), WithSettle(0))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	c := &computer{}
	ran := make(chan error, 1)
	watched := c.moves(testLook)
	go func() { ran <- session.runWatching(context.Background(), watched) }()
	waitFor(t, session.Connected)
	proxy.silence()
	moved := time.Now()
	c.goTo(elsewhere)
	waitFor(t, func() bool { return proxy.opened() == 2 && session.Connected() })
	if after := time.Since(moved); after > 1500*time.Millisecond {
		t.Fatalf("the new link came %v after the move", after)
	}
	if err := session.Emit(context.Background(), "still.there", Data{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(session.Close(context.Background()), <-ran); err != nil {
		t.Fatal(err)
	}
}
