// SPDX-License-Identifier: GPL-3.0-or-later

package state

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func at(hour int) time.Time {
	return time.Date(2026, 12, 15, hour, 0, 0, 0, time.UTC)
}

// stamp is the cursor time as the subscription sends it when it covers more
// than one topic: seconds since the epoch.
func stamp(hour int) string {
	return strconv.FormatInt(at(hour).Unix(), 10)
}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(%q) = %v; want no error", dir, err)
	}
	return s
}

func TestSetNeverMovesTheCursorBack(t *testing.T) {
	s := open(t, t.TempDir())
	if err := s.Set("ops", "m3", at(9)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}
	// The server answers a since it cannot resolve from the beginning of its
	// cache: those old messages must not drag the cursor with them.
	if err := s.Set("ops", "m1", at(7)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}
	c, ok := s.Last("ops")
	if !ok || c.ID != "m3" {
		t.Errorf("the cursor is %q (%v); want m3: it must not go back", c.ID, ok)
	}
	if err := s.Set("ops", "m4", at(10)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}
	if c, _ := s.Last("ops"); c.ID != "m4" {
		t.Errorf("the cursor is %q; want m4: it has to keep moving forward", c.ID)
	}
}

func TestResume(t *testing.T) {
	cases := []struct {
		name    string
		cursors map[string]Cursor
		topics  []string
		want    string
		comment string
	}{
		{
			name:   "no cursor at all",
			topics: []string{"ops"},
			want:   "",
		},
		{
			name:    "one topic",
			cursors: map[string]Cursor{"ops": {ID: "m3", Time: at(9)}},
			topics:  []string{"ops"},
			want:    "m3",
			comment: "one topic resumes from the id, which is exact",
		},
		{
			name: "a configured topic without a cursor contributes nothing",
			cursors: map[string]Cursor{
				"ops": {ID: "m3", Time: at(9)},
			},
			topics:  []string{"ops", "other"},
			want:    stamp(9),
			comment: "several topics resume from the time, not from an id",
		},
		{
			name: "two topics share the oldest of their cursors",
			cursors: map[string]Cursor{
				"ops":    {ID: "m3", Time: at(9)},
				"builds": {ID: "b1", Time: at(7)},
			},
			topics:  []string{"ops", "builds"},
			want:    stamp(7),
			comment: "the older cursor cannot skip either topic",
		},
		{
			name: "the configured order does not change the answer",
			cursors: map[string]Cursor{
				"ops":    {ID: "m3", Time: at(9)},
				"builds": {ID: "b1", Time: at(7)},
			},
			topics: []string{"builds", "ops"},
			want:   stamp(7),
		},
		{
			name: "a stored topic that is no longer configured is ignored",
			cursors: map[string]Cursor{
				"other": {ID: "x1", Time: at(1)},
			},
			topics: []string{"ops"},
			want:   "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, t.TempDir())
			for topic, cur := range c.cursors {
				if err := s.Set(topic, cur.ID, cur.Time); err != nil {
					t.Fatalf("Set(%q, %q) = %v; want no error", topic, cur.ID, err)
				}
			}
			if got := s.Resume(c.topics); got != c.want {
				t.Errorf("Resume(%v) = %q; want %q (%s)", c.topics, got, c.want, c.comment)
			}
		})
	}
}

func TestSetAndLast(t *testing.T) {
	s := open(t, t.TempDir())
	if _, ok := s.Last("ops"); ok {
		t.Error("Last() on a new store reported a cursor")
	}
	if err := s.Set("ops", "m1", at(8)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}
	got, ok := s.Last("ops")
	if !ok || got.ID != "m1" || !got.Time.Equal(at(8)) {
		t.Errorf("Last() = %+v, %v; want m1 at 08:00", got, ok)
	}
}

// TestSurvivesReopening is the whole point of the package: what was read stays
// read across restarts, whatever happens to the messages.
func TestSurvivesReopening(t *testing.T) {
	dir := t.TempDir()
	first := open(t, dir)
	if err := first.Set("ops", "m7", at(10)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}

	second := open(t, dir)
	if got := second.Resume([]string{"ops"}); got != "m7" {
		t.Errorf("Resume() after reopening = %q; want %q", got, "m7")
	}
}

func TestForget(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Set("ops", "m1", at(8)); err != nil {
		t.Fatalf("Set() = %v", err)
	}
	if err := s.Forget("ops"); err != nil {
		t.Fatalf("Forget() = %v", err)
	}
	if _, ok := open(t, dir).Last("ops"); ok {
		t.Error("the cursor came back after Forget() and reopening")
	}
}

func TestSetIgnoresAnEmptyID(t *testing.T) {
	s := open(t, t.TempDir())
	if err := s.Set("ops", "", at(8)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}
	if _, ok := s.Last("ops"); ok {
		t.Error("an empty id was stored as a cursor")
	}
}

func TestBrokenFileStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("writing the file: %v", err)
	}
	s := open(t, dir)
	if len(s.Warnings()) == 0 {
		t.Error("a broken file was not reported as a warning")
	}
	if got := s.Resume([]string{"ops"}); got != "" {
		t.Errorf("Resume() on a broken file = %q; want it empty", got)
	}
}

func TestUnknownVersionStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	body := `{"version": 99, "topics": {"ops": {"id": "m1", "time": "2026-12-15T08:00:00Z"}}}`
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(body), 0o600); err != nil {
		t.Fatalf("writing the file: %v", err)
	}
	s := open(t, dir)
	if len(s.Warnings()) == 0 {
		t.Error("an unknown version was not reported as a warning")
	}
	if got := s.Resume([]string{"ops"}); got != "" {
		t.Errorf("Resume() with an unknown version = %q; want it empty", got)
	}
}

func TestFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Set("ops", "m1", at(8)); err != nil {
		t.Fatalf("Set() = %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatalf("Stat() = %v", err)
	}
	if got := info.Mode().Perm(); got != fileMode {
		t.Errorf("file mode = %04o; want %04o", got, fileMode)
	}
}

func TestDefaultDirUsesTheCacheDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	got, err := DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir() = %v; want no error", err)
	}
	want := filepath.Join(dir, dirName)
	if got != want {
		t.Errorf("DefaultDir() = %q; want %q", got, want)
	}
}
