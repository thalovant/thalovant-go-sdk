package thalovant

import (
	"context"
	"errors"
	"fmt"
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
// hub that refused the credentials or changed its key will say so again.
func questionWorthWaitingFor(err error) bool {
	if errors.Is(err, ErrHubRefused) || errors.Is(err, ErrClientKeyRejected) || errors.Is(err, ErrHubKeyChanged) {
		return false
	}
	return errors.Is(err, ErrConnection) || errors.Is(err, ErrTimeout)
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
