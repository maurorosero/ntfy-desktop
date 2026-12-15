// SPDX-License-Identifier: GPL-3.0-or-later

package sound

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakePlayer stands in for the desktop: it records what was asked and can be
// made to fail.
type fakePlayer struct {
	ran   int
	order string
	err   error
	looks []string
}

func (f *fakePlayer) lookPath(name string) (string, error) {
	f.looks = append(f.looks, name)
	// Only the second one exists, so the choice has to walk the list.
	if name == "paplay" {
		return "/usr/bin/paplay", nil
	}
	return "", errors.New("not found")
}

func (f *fakePlayer) run(_ context.Context, name string, args ...string) error {
	f.ran++
	f.order = name
	return f.err
}

func newFake(t *testing.T, file string, cooldown time.Duration) (*Player, *fakePlayer) {
	t.Helper()
	p := New(file, cooldown)
	f := &fakePlayer{}
	p.look, p.run = f.lookPath, f.run
	return p, f
}

func TestPlayUsesTheFirstPlayerThatExists(t *testing.T) {
	p, f := newFake(t, "/tmp/alarma.oga", 0)
	if _, err := p.Play(context.Background()); err != nil {
		t.Fatalf("Play() = %v; want no error", err)
	}
	if f.ran != 1 {
		t.Fatalf("the player ran %d times; want 1", f.ran)
	}
	if f.order != "/usr/bin/paplay" {
		t.Errorf("played with %q; want the first one that exists", f.order)
	}
	if len(f.looks) != 2 || f.looks[0] != "pw-play" || f.looks[1] != "paplay" {
		t.Errorf("looked for %v; want pw-play then paplay", f.looks)
	}
}

// TestTheCooldownStopsASecondSound is what keeps fifty messages from becoming a
// machine gun.
func TestTheCooldownStopsASecondSound(t *testing.T) {
	p, f := newFake(t, "/tmp/alarma.oga", 5*time.Second)
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return at }

	if played, _ := p.Play(context.Background()); !played {
		t.Fatal("the first sound did not play")
	}
	if played, _ := p.Play(context.Background()); played {
		t.Error("the second sound played inside the cooldown")
	}
	if f.ran != 1 {
		t.Errorf("the player ran %d times; want 1", f.ran)
	}

	at = at.Add(6 * time.Second)
	if played, _ := p.Play(context.Background()); !played {
		t.Error("the sound did not play after the cooldown")
	}
	if f.ran != 2 {
		t.Errorf("the player ran %d times; want 2", f.ran)
	}
}

func TestNoPlayerIsReported(t *testing.T) {
	p := New("/tmp/alarma.oga", 0)
	p.look = func(string) (string, error) { return "", errors.New("not found") }
	_, err := p.Play(context.Background())
	if err == nil {
		t.Fatal("Play() without players = no error; want it reported")
	}
	if !strings.Contains(err.Error(), "no sound player") {
		t.Errorf("error = %v; want it to say there is no player", err)
	}
}

func TestNoDefaultSoundIsSilenceNotFailure(t *testing.T) {
	p, f := newFake(t, "", 0)
	// The fallbacks are absolute paths of this machine; if none exists, the
	// player answers silence and says no error.
	played, err := p.Play(context.Background())
	if err != nil {
		t.Fatalf("Play() = %v; want silence without an error", err)
	}
	if played {
		t.Log("a themed sound exists on this machine and it played")
	}
	if f.ran > 1 {
		t.Errorf("the player ran %d times", f.ran)
	}
}
