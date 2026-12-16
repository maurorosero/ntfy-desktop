// SPDX-License-Identifier: GPL-3.0-or-later

// Package state keeps where the subscription resumes from, separately from the
// history.
//
// The two are not the same question. The history is a cache of what the person
// missed and can be emptied at any time; the cursor is how far the person has
// read. Keeping the cursor in the history made clearing the messages pull the
// whole server cache back, which is the opposite of what clearing means.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	// dirName is the subdirectory under the user cache directory, shared with
	// the history: one directory per client, not one per feature.
	dirName = "ntfy-desktop"
	// fileName holds the cursors. It is not a history file and never grows.
	fileName = "cursor.json"
	// version is the schema of the file. An unknown version is discarded, not
	// guessed: the cost is resuming from now.
	version = 1
	// fileMode keeps the file private: it says what the person has read.
	fileMode = 0o600
)

// Cursor is how far a topic has been read: the last message seen and when.
type Cursor struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
}

// file is what the cursor file holds on disk.
//
// Delivered is not the history: it is what the client handed to the person, and it
// outlives the messages they may have cleared. Without it, a server that answers a
// since from the beginning of its cache — or from the same second — would show them
// the same notifications again.
type file struct {
	Version   int                 `json:"version"`
	Topics    map[string]Cursor   `json:"topics"`
	Delivered map[string][]string `json:"delivered,omitempty"`
}

// Store is the set of cursors, one per topic, backed by a file.
type Store struct {
	mu        sync.Mutex
	path      string
	topics    map[string]Cursor
	delivered map[string][]string
	warnings  []error
}

// DefaultDir is where the cursors of the current user live. It is the same
// directory the history uses, so a backup or a removal takes both.
func DefaultDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locating the user cache directory: %w", err)
	}
	return filepath.Join(dir, dirName), nil
}

// Open reads the cursors of dir.
//
// A file that cannot be understood is not an error: it is discarded with a
// warning and the store starts empty, which resumes from now. Failing here
// would leave the client unable to start over a cache file.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", dir, err)
	}
	s := &Store{
		path:      filepath.Join(dir, fileName),
		topics:    map[string]Cursor{},
		delivered: map[string][]string{},
	}

	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("reading %s: %w", s.path, err)
	}

	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		s.warnings = append(s.warnings, fmt.Errorf("%s is not a cursor file: %w", s.path, err))
		return s, nil
	}
	if f.Version != version {
		s.warnings = append(s.warnings, fmt.Errorf("%s has version %d, want %d", s.path, f.Version, version))
		return s, nil
	}
	for topic, c := range f.Topics {
		if c.ID != "" {
			s.topics[topic] = c
		}
	}
	for topic, ids := range f.Delivered {
		s.delivered[topic] = ids
	}
	return s, nil
}

// Warnings reports what was discarded while opening. They are not fatal and
// have to be logged by the caller, which is the only one that knows how.
func (s *Store) Warnings() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.warnings...)
}

// Path is the file the store writes to.
func (s *Store) Path() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.path
}

// Last is the cursor of a topic.
func (s *Store) Last(topic string) (Cursor, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.topics[topic]
	return c, ok
}

// Set moves the cursor of a topic forward and saves the file.
//
// An empty id is ignored: it would resume the subscription from the beginning,
// which is never what a caller means. And it never goes back: after the server
// answers with the beginning of its cache — which it does for a since it cannot
// resolve — the old messages would otherwise drag the cursor with them, and every
// later connection would replay from there.
func (s *Store) Set(topic, id string, when time.Time) error {
	if topic == "" || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if actual, ok := s.topics[topic]; ok && actual.Time.After(when) {
		return nil
	}
	s.topics[topic] = Cursor{ID: id, Time: when}
	return s.save()
}

// Time is how far a topic has been read, so a subscription can tell apart what it
// asked for from what the server sent anyway.
func (s *Store) Time(topic string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.topics[topic]
	return c.Time, ok
}

// Forget drops the cursor of a topic, so it resumes from now.
func (s *Store) Forget(topic string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.topics[topic]; !ok {
		return nil
	}
	delete(s.topics, topic)
	return s.save()
}

// Resume is where a subscription to several topics resumes from.
//
// The protocol takes one since for a whole subscription. With a single topic
// the cursor id is exact, so it is used. With several it is not: an id belongs
// to one topic, and the server answers the others from the beginning of their
// cache, which re-delivers what was already read. There the cursor time is used
// instead, in seconds, which every topic can honour; the border second may come
// back and the history keeps it from being shown twice.
func (s *Store) Resume(topics []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var oldest Cursor
	found := false
	for _, topic := range topics {
		c, ok := s.topics[topic]
		if !ok {
			continue
		}
		if !found || c.Time.Before(oldest.Time) {
			oldest, found = c, true
		}
	}
	if !found {
		return ""
	}
	if len(topics) > 1 {
		return strconv.FormatInt(oldest.Time.Unix(), 10)
	}
	return oldest.ID
}

// save writes the file through a temporary one, so a crash leaves either the
// old cursors or the new ones and never half a file.
func (s *Store) save() error {
	f := file{Version: version, Topics: s.topics, Delivered: s.delivered}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the cursors: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(s.path), fileName+".*")
	if err != nil {
		return fmt.Errorf("creating a temporary cursor file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op once the rename succeeded

	if err := tmp.Chmod(fileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("setting permissions on %s: %w", name, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", name, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("syncing %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", name, err)
	}
	if err := os.Rename(name, s.path); err != nil {
		return fmt.Errorf("renaming %s to %s: %w", name, s.path, err)
	}
	return nil
}

// maxDelivered is how many delivered ids a topic remembers. The history the person
// sees can be cleared; this cannot, and a few hundred ids cover far more than the
// messages a cache keeps for the short while a reconnect needs.
const maxDelivered = 200

// Delivered reports whether the message was already handed over, whether or not it
// is still in the history.
func (s *Store) Delivered(topic, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, visto := range s.delivered[topic] {
		if visto == id {
			return true
		}
	}
	return false
}

// MarkDelivered remembers a message as handed over. It never fails: losing this
// record at worst shows a message twice, which is the lesser evil.
func (s *Store) MarkDelivered(topic, id string) error {
	if topic == "" || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, visto := range s.delivered[topic] {
		if visto == id {
			return nil // ya estaba: nada que guardar (y el mutex no es reentrante)
		}
	}
	ids := append(s.delivered[topic], id)
	if len(ids) > maxDelivered {
		ids = ids[len(ids)-maxDelivered:]
	}
	s.delivered[topic] = ids
	return s.save()
}
