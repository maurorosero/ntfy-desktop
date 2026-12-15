// SPDX-License-Identifier: GPL-3.0-or-later

package pause

import (
	"testing"
	"time"
)

// clock is a hand-held clock, so the tests do not sleep.
func clock(g *Gate, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = func() time.Time { return at }
}

func TestANewGateIsOpen(t *testing.T) {
	g := New()
	if g.Muted() {
		t.Error("a new gate is muted; want it open")
	}
}

func TestPauseSilencesUntilItEnds(t *testing.T) {
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	g := New()
	clock(g, start)

	g.Pause(30 * time.Minute)
	if !g.Muted() {
		t.Fatal("the gate is open right after pausing it")
	}
	until, paused := g.Paused()
	if want := start.Add(30 * time.Minute); !paused || !until.Equal(want) {
		t.Errorf("Paused() = %v, %v; want %v, true", until, paused, want)
	}

	clock(g, start.Add(29*time.Minute))
	if !g.Muted() {
		t.Error("the gate opened before its time")
	}

	// The pause runs out on its own: no timer, no callback, no stuck client.
	clock(g, start.Add(31*time.Minute))
	if g.Muted() {
		t.Error("the gate is still muted after the pause ended")
	}
	if _, paused := g.Paused(); paused {
		t.Error("the expired pause was not cleared")
	}
}

func TestResumeLiftsWhatIsLeft(t *testing.T) {
	g := New()
	g.Pause(2 * time.Hour)
	g.Resume()
	if g.Muted() {
		t.Error("the gate is muted after Resume()")
	}
}

func TestPausingForNothingIsResuming(t *testing.T) {
	g := New()
	g.Pause(time.Hour)
	g.Pause(0)
	if g.Muted() {
		t.Error("pausing for zero kept the gate muted; want it open")
	}
}
