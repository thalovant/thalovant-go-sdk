package thalovant

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// A question asked while the link is down for a moment (a hub restart, a
// network roam) waits for the link and is sent then. It is sent at most once:
// only a send that failed before its first byte is tried again, because the
// hub runs every copy it receives -- a light switched twice, two timers.

// questionWindow is how long a question waits for its link, from the first
// failure; the caller's own deadline shortens it.
const questionWindow = 6 * time.Second

// questionLastLook is how long before the window ends the last attempt is
// made, so a link back late in the window is still used.
const questionLastLook = 250 * time.Millisecond

// questionPauses are the waits between two attempts; the last one repeats.
var questionPauses = []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 2 * time.Second}

// notSentError marks a send that failed before any of it was written.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

// notSent marks err as raised before the first byte of a message was written.
func notSent(err error) error { return &notSentError{err: err} }

func isNotSent(err error) bool {
	var marked *notSentError
	return errors.As(err, &marked)
}

// questionWorthWaitingFor reports whether err is a link that may come back. A
// hub that refused the credentials or changed its key will say so again, and so
// will this SDK about a ws:// endpoint it does not dial.
func questionWorthWaitingFor(err error) bool {
	if errors.Is(err, ErrCleartextRefused) || errors.Is(err, ErrHubRefused) || errors.Is(err, ErrClientKeyRejected) || errors.Is(err, ErrHubKeyChanged) {
		return false
	}
	return errors.Is(err, ErrConnection) || errors.Is(err, ErrTimeout)
}

// questionSend follows one question to its first byte. It is what tells a
// question that is still queued, behind another send or a dial, from one the
// hub may have: the first can be withdrawn, and is then never written.
type questionSend struct {
	mu               sync.Mutex
	by               time.Time // nothing of the question is written at or after this
	begun, withdrawn bool
}

type questionSendKey struct{}

func withQuestionSend(ctx context.Context, send *questionSend) context.Context {
	return context.WithValue(ctx, questionSendKey{}, send)
}

// questionSendOf is the question ctx sends, nil for any other send. Every
// method answers a nil questionSend.
func questionSendOf(ctx context.Context) *questionSend {
	send, _ := ctx.Value(questionSendKey{}).(*questionSend)
	return send
}

// writeBy moves the time after which nothing is written.
func (s *questionSend) writeBy(by time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = by
}

// queue says that nothing is written yet, or that what was tried wrote
// nothing: a transport calls it before it waits for its own send lock.
func (s *questionSend) queue() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.begun = false
}

// begin is asked for with the send lock held, just before the first byte. An
// error means it is too late, and nothing may be written.
func (s *questionSend) begin() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.withdrawn || !time.Now().Before(s.by) {
		return fmt.Errorf("%w: %w: the question was still waiting its turn when its time ran out", ErrTimeout, errNothingSent)
	}
	s.begun = true
	return nil
}

// withdraw keeps a question that is still queued from ever being written. It
// reports false when some of it may be with the hub already.
func (s *questionSend) withdraw() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.begun {
		s.withdrawn = true
	}
	return s.withdrawn
}

// admission bounds the wait for a send lock: by ctx and, for a question, by
// the time it must be out. Only the wait: a write that has begun is finished.
func admission(ctx context.Context) (context.Context, context.CancelFunc) {
	send := questionSendOf(ctx)
	if send == nil {
		return ctx, func() {}
	}
	send.mu.Lock()
	by := send.by
	send.mu.Unlock()
	return context.WithDeadline(ctx, by)
}

// lockToSend takes the lock a transport sends under. While it waits, a question
// counts as queued, and a wait that ends has sent nothing.
func lockToSend(ctx context.Context, gate *contextMutex) error {
	questionSendOf(ctx).queue()
	waiting, stopWaiting := admission(ctx)
	defer stopWaiting()
	if err := gate.Lock(waiting); err != nil {
		return fmt.Errorf("%w: %w: %w", ErrTimeout, errNothingSent, err)
	}
	return nil
}

// unsentError is why a question failed without any of it being written, which
// says nothing against the link. It reads as err and matches errNothingSent.
type unsentError struct{ err error }

func (e *unsentError) Error() string   { return e.err.Error() }
func (e *unsentError) Unwrap() []error { return []error{e.err, errNothingSent} }

// errQuestionLate is a question whose recovery window ended before it was sent.
func errQuestionLate() error {
	return fmt.Errorf("%w: the link to the hub did not come back in time to send the question", ErrConnection)
}

// questionWait is one question's window for getting its link back.
type questionWait struct {
	sendBy time.Time
	step   int
	// whole: the window was not shortened by the caller's deadline, so running
	// out of it says the link is really gone.
	whole bool
}

func newQuestionWait(deadline time.Time) *questionWait {
	by, whole := time.Now().Add(questionWindow), true
	if !deadline.IsZero() && deadline.Before(by) {
		by, whole = deadline, false
	}
	return &questionWait{sendBy: by, whole: whole}
}

// expired reports whether it is too late to send the question.
func (w *questionWait) expired() bool { return !time.Now().Before(w.sendBy) }

// until calls attempt, pausing before each call, until one succeeds, one fails
// for good, the window is spent, ctx ends or stopped says so. spent is true
// only when the window ran out.
func (w *questionWait) until(ctx context.Context, stopped func() bool, cause error, attempt func(context.Context) error) (err error, spent bool) {
	last := cause
	for {
		latest := time.Until(w.sendBy) - questionLastLook
		if latest <= 10*time.Millisecond {
			return last, true
		}
		pause := min(questionPauses[min(w.step, len(questionPauses)-1)], latest)
		w.step++
		resume := time.Now().Add(pause)
		for time.Now().Before(resume) {
			if stopped() {
				return last, false
			}
			timer := time.NewTimer(min(50*time.Millisecond, time.Until(resume)))
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err()), false
			case <-timer.C:
			}
		}
		if stopped() {
			return last, false
		}
		bounded, cancel := context.WithDeadline(ctx, w.sendBy)
		err = attempt(bounded)
		cancel()
		switch {
		case err == nil:
			return nil, false
		case ctx.Err() != nil:
			return fmt.Errorf("%w: %w", ErrTimeout, ctx.Err()), false
		case !questionWorthWaitingFor(err):
			return err, false
		}
		if !w.expired() {
			last = err
		}
	}
}
