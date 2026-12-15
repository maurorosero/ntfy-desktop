// SPDX-License-Identifier: GPL-3.0-or-later

// Package pause answers one question: should this message be shown right now.
//
// It is a promise with an end. A pause is always "for a while" and never "until
// somebody remembers": a client that stops notifying and forgets why is worse
// than one that never stopped.
package pause

import (
	"sync"
	"time"
)

// Gate is the pause of one running client.
type Gate struct {
	mu    sync.Mutex
	until time.Time
	now   func() time.Time
}

// New returns a gate that is not paused.
func New() *Gate {
	return &Gate{now: time.Now}
}

// Pause silences the notifications for d, counted from now.
//
// Pausing for zero or less is the same as resuming: it is what a caller means
// when it computes the end of a pause that already passed.
func (g *Gate) Pause(d time.Duration) {
	if d <= 0 {
		g.Resume()
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = g.now().Add(d)
}

// Resume lifts the pause, whatever is left of it.
func (g *Gate) Resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = time.Time{}
}

// Paused reports whether the notifications are silenced and until when.
//
// A pause that ran out answers false and clears itself: the gate does not need a
// timer to be correct, and a client that was asleep when the time came is not
// stuck.
func (g *Gate) Paused() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.until.IsZero() {
		return time.Time{}, false
	}
	if !g.now().Before(g.until) {
		g.until = time.Time{}
		return time.Time{}, false
	}
	return g.until, true
}

// Muted is Paused without the time, for the call sites that only branch.
func (g *Gate) Muted() bool {
	_, paused := g.Paused()
	return paused
}
