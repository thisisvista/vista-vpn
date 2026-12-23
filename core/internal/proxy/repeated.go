package proxy

import (
	"errors"
	"sync"
	"time"
)

// NotConnected marks a connection failure already reported by the engine's
// wake path. Waiting client connections must not repeat the same outage warning.
func NotConnected(err error) error {
	if err == nil {
		return nil
	}
	return notConnectedError{err}
}

type notConnectedError struct{ err error }

func (e notConnectedError) Error() string { return e.err.Error() }
func (e notConnectedError) Unwrap() error { return e.err }

func isNotConnected(err error) bool {
	var nc notConnectedError
	return errors.As(err, &nc)
}

// repeatWindow is how long one reason stays collapsed before the log says
// again that it is still going, with a count.
const repeatWindow = 30 * time.Second

// repeatedFailures collapses identical warnings from one outage. The first
// is logged immediately; repeats are counted until the reason changes, the
// window expires, or service recovers.
type repeatedFailures struct {
	mu     sync.Mutex
	reason string
	at     time.Time
	held   int
	last   time.Time // when the last failure came, logged or held
}

func (r *repeatedFailures) note(reason string) (log bool, held int) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = now
	if reason == r.reason && now.Sub(r.at) < repeatWindow {
		r.held++
		return false, 0
	}
	held, r.held = r.held, 0
	r.reason, r.at = reason, now
	return true, held
}

// settledQuiet closes a burst only after failures have stopped for quiet.
// A successful connection in the middle of an outage must not reset its count.
func (r *repeatedFailures) settledQuiet(quiet time.Duration) (reason string, held int) {
	r.mu.Lock()
	still := !r.last.IsZero() && time.Since(r.last) < quiet
	r.mu.Unlock()
	if still {
		return "", 0
	}
	return r.settled()
}

func (r *repeatedFailures) settled() (reason string, held int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held == 0 && r.reason == "" {
		return "", 0
	}
	reason, held = r.reason, r.held
	r.reason, r.held, r.at = "", 0, time.Time{}
	return reason, held
}
