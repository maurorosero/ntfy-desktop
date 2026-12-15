// SPDX-License-Identifier: GPL-3.0-or-later

// Package sound plays the alarm of a message.
//
// It is the second half of the sound: the first is the hint the desktop reads
// and reproduces with its own theme (see notify). This one exists because a
// desktop without a sound server, or with a theme that ignores the hint, would
// otherwise be silent for the message the person cared about.
package sound

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// fallbacks are the sounds played when the configuration asks for the default
// one and the desktop's theme is not at hand.
var fallbacks = []string{
	"/usr/share/sounds/freedesktop/stereo/message-new-instant.oga",
	"/usr/share/sounds/freedesktop/stereo/message.oga",
	"/usr/share/sounds/freedesktop/stereo/bell.oga",
}

// players are the programs that can play a file, in the order they are tried.
// Each entry says how to build its arguments, because they do not agree.
var players = []struct {
	name string
	args func(file string) []string
}{
	{"pw-play", func(f string) []string { return []string{f} }},
	{"paplay", func(f string) []string { return []string{f} }},
	{"aplay", func(f string) []string { return []string{"-q", f} }},
	{"ffplay", func(f string) []string { return []string{"-nodisp", "-autoexit", "-loglevel", "quiet", f} }},
}

// Player plays the alarm, at most once every cooldown.
//
// The cooldown is not a nicety: fifty messages in a row are fifty notifications
// and must not be fifty sounds, or the person turns the alarm off for good.
type Player struct {
	mu       sync.Mutex
	file     string
	cooldown time.Duration
	last     time.Time
	now      func() time.Time

	look func(string) (string, error)
	run  func(ctx context.Context, name string, args ...string) error
}

// New returns a player for file, which may be empty to use the desktop's sound.
func New(file string, cooldown time.Duration) *Player {
	return &Player{
		file:     file,
		cooldown: cooldown,
		now:      time.Now,
		look:     exec.LookPath,
		run: func(ctx context.Context, name string, args ...string) error {
			return exec.CommandContext(ctx, name, args...).Run()
		},
	}
}

// Play makes the sound, unless it is too soon after the last one.
//
// It answers whether it played, so the caller can log the reason without asking
// twice.
func (p *Player) Play(ctx context.Context) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.cooldown > 0 && !p.last.IsZero() && p.now().Sub(p.last) < p.cooldown {
		return false, nil
	}

	file := p.file
	if file == "" {
		file = firstExisting(fallbacks)
		if file == "" {
			// No theme sounds on this machine: silence, not a failure.
			return false, nil
		}
	}

	name, args, ok := p.picker(file)
	if !ok {
		return false, fmt.Errorf("no sound player found: tried pw-play, paplay, aplay and ffplay")
	}

	p.last = p.now()
	if err := p.run(ctx, name, args...); err != nil {
		return false, fmt.Errorf("playing %s with %s: %w", file, name, err)
	}
	return true, nil
}

// picker is the first player that exists, with its arguments.
func (p *Player) picker(file string) (string, []string, bool) {
	for _, candidate := range players {
		path, err := p.look(candidate.name)
		if err != nil {
			continue
		}
		return path, candidate.args(file), true
	}
	return "", nil, false
}

// firstExisting is the first file of the list that exists.
func firstExisting(files []string) string {
	for _, f := range files {
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return ""
}
