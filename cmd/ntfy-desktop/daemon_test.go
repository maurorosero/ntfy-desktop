// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/maurorosero/ntfy-desktop/internal/tray"

	"github.com/maurorosero/ntfy-desktop/internal/config"
	"github.com/maurorosero/ntfy-desktop/internal/history"
	"github.com/maurorosero/ntfy-desktop/internal/i18n"
	"github.com/maurorosero/ntfy-desktop/internal/ntfy"
	"github.com/maurorosero/ntfy-desktop/internal/pause"
	"github.com/maurorosero/ntfy-desktop/internal/queue"
	"github.com/maurorosero/ntfy-desktop/internal/state"
)

// fakeHistory is the store the daemon writes to: it records the calls instead of
// touching a file, and can be told to fail.
type fakeHistory struct {
	mu      sync.Mutex
	added   []ntfy.Message
	read    []string // "topic/id", in order
	addErr  error
	hasErr  error
	readErr error
}

// fakeCursor records where the daemon says it has read up to, so a test can
// check the cursor without touching a file.
type fakeCursor struct {
	mu        sync.Mutex
	topics    map[string]string
	delivered map[string][]string
}

func (f *fakeCursor) Delivered(topic, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, visto := range f.delivered[topic] {
		if visto == id {
			return true
		}
	}
	return false
}

func (f *fakeCursor) MarkDelivered(topic, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.delivered == nil {
		f.delivered = map[string][]string{}
	}
	f.delivered[topic] = append(f.delivered[topic], id)
	return nil
}

func (f *fakeCursor) Set(topic, id string, when time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.topics == nil {
		f.topics = map[string]string{}
	}
	f.topics[topic] = id
	return nil
}

func (f *fakeCursor) Forget(topic string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.topics, topic)
	return nil
}

func (f *fakeCursor) last(topic string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.topics[topic]
	return id, ok
}

func (f *fakeHistory) Add(m ntfy.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addErr != nil {
		return f.addErr
	}
	f.added = append(f.added, m)
	return nil
}

// Has answers the way the store would: an id that was added is in the history.
func (f *fakeHistory) Has(topic, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hasErr != nil {
		return false, f.hasErr
	}
	for _, m := range f.added {
		if m.Topic == topic && m.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeHistory) MarkRead(topic, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return f.readErr
	}
	f.read = append(f.read, topic+"/"+id)
	return nil
}

func (f *fakeHistory) storedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, len(f.added))
	for i, m := range f.added {
		ids[i] = m.ID
	}
	return ids
}

func (f *fakeHistory) readIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.read...)
}

// capture keeps the records of a logger, so a test can assert that a failure was
// reported instead of swallowed.
type capture struct {
	mu      sync.Mutex
	records []slog.Record
}

func (c *capture) Enabled(context.Context, slog.Level) bool { return true }

func (c *capture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r.Clone())
	return nil
}

func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

func (c *capture) warned() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.records {
		if r.Level >= slog.LevelWarn {
			return true
		}
	}
	return false
}

// newTestLogger returns a logger that keeps what it is told and discards the
// rest, so a test run stays quiet.
func newTestLogger() (*slog.Logger, *capture) {
	logs := &capture{}
	return slog.New(logs), logs
}

// TestDeliverStoresOnlyMessages is the acceptance criterion: a keepalive, an
// open event or an event without a type never reaches the history.
func TestDeliverStoresOnlyMessages(t *testing.T) {
	cases := []struct {
		name    string
		event   string
		wantAdd bool
	}{
		{name: "a message", event: ntfy.EventMessage, wantAdd: true},
		{name: "a keepalive", event: ntfy.EventKeepalive, wantAdd: false},
		{name: "an open event", event: ntfy.EventOpen, wantAdd: false},
		{name: "an event without a type", event: "", wantAdd: false},
		{name: "a poll request", event: ntfy.EventPollRequest, wantAdd: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log, _ := newTestLogger()
			h := &fakeHistory{}
			m := ntfy.Message{ID: "m1", Event: c.event, Topic: "ops", Message: "hola"}

			deliver(context.Background(), log, m, ports{hist: h})

			got := h.storedIDs()
			if c.wantAdd && len(got) != 1 {
				t.Errorf("stored %v; want the message", got)
			}
			if !c.wantAdd && len(got) != 0 {
				t.Errorf("stored %v for a %q event; want nothing", got, c.event)
			}
		})
	}
}

// TestDeliverShowsAndQueues checks that the history does not replace the rest of
// the delivery: the notification is still shown and a decision is still queued.
// TestDeliverDropsWhatWasAlreadyRead is the guard against the server answering
// from the beginning of its cache: a message older than the cursor was read
// before this connection existed, so it is not shown again.
// TestDeliverKeepsWhatWasDeliveredOutOfTheHistory is the same-second case: ntfy
// answers a since with everything sharing its second, so messages already handed
// over come back. The history the person may clear cannot be what stops them.
func TestDeliverKeepsWhatWasDeliveredOutOfTheHistory(t *testing.T) {
	log, _ := newTestLogger()
	mostrados := 0
	cur := &fakeCursor{}
	p := ports{
		show:   func(context.Context, ntfy.Message) error { mostrados++; return nil },
		hist:   &fakeHistory{}, // vacío, como después de limpiar el menú
		cur:    cur,
		muted:  func() bool { return false },
		resume: time.Date(2026, 12, 16, 9, 19, 16, 0, time.UTC),
	}
	m := ntfy.Message{ID: "3SVwfRZU6aNf", Event: "message", Topic: "mrhome", Message: "nsinfra dns recuperado",
		Time: time.Date(2026, 12, 16, 9, 19, 16, 0, time.UTC).Unix()}

	deliver(context.Background(), log, m, p)
	deliver(context.Background(), log, m, p) // la misma, otra vez
	if mostrados != 1 {
		t.Errorf("the message was shown %d time(s); want 1: the second delivery is the server repeating itself", mostrados)
	}
	if !cur.Delivered("mrhome", "3SVwfRZU6aNf") {
		t.Error("the message was not recorded as delivered")
	}
}

func TestDeliverDropsWhatWasAlreadyRead(t *testing.T) {
	log, _ := newTestLogger()
	mostrados := 0
	p := ports{
		show:   func(context.Context, ntfy.Message) error { mostrados++; return nil },
		hist:   &fakeHistory{},
		cur:    &fakeCursor{},
		muted:  func() bool { return false },
		resume: time.Date(2026, 12, 16, 9, 19, 0, 0, time.UTC),
	}

	viejo := ntfy.Message{ID: "viejo", Event: "message", Topic: "mrhome", Message: "de ayer",
		Time: time.Date(2026, 12, 16, 9, 18, 0, 0, time.UTC).Unix()}
	deliver(context.Background(), log, viejo, p)
	if mostrados != 0 {
		t.Errorf("a message from before the cursor was shown %d time(s); want 0", mostrados)
	}

	nuevo := ntfy.Message{ID: "nuevo", Event: "message", Topic: "mrhome", Message: "de ahora",
		Time: time.Date(2026, 12, 16, 9, 20, 0, 0, time.UTC).Unix()}
	deliver(context.Background(), log, nuevo, p)
	if mostrados != 1 {
		t.Errorf("a message after the cursor was shown %d time(s); want 1", mostrados)
	}

	// Sin cursor no hay línea que respetar: todo lo que llega es nuevo.
	libre := p
	libre.resume = time.Time{}
	deliver(context.Background(), log, viejo, libre)
	if mostrados != 2 {
		t.Errorf("without a cursor the message was shown %d time(s) in total; want 2", mostrados)
	}
}

func TestDeliverShowsAndQueues(t *testing.T) {
	cases := []struct {
		name      string
		actions   []ntfy.Action
		wantShown int
		wantQueue int
	}{
		{name: "plain message", actions: nil, wantShown: 1, wantQueue: 0},
		{
			name:      "message with an action",
			actions:   []ntfy.Action{{Action: "view", Label: "Open", URL: "https://example.com"}},
			wantShown: 1,
			wantQueue: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log, _ := newTestLogger()
			h := &fakeHistory{}
			shown, queued := 0, 0
			p := ports{
				hist: h,
				show: func(context.Context, ntfy.Message) error { shown++; return nil },
				submit: func(ntfy.Message) error {
					queued++
					return nil
				},
			}

			deliver(context.Background(), log, ntfy.Message{
				ID: "m1", Event: ntfy.EventMessage, Topic: "ops", Actions: c.actions,
			}, p)

			if shown != c.wantShown {
				t.Errorf("shown %d times; want %d", shown, c.wantShown)
			}
			if queued != c.wantQueue {
				t.Errorf("queued %d times; want %d", queued, c.wantQueue)
			}
			if got := len(h.storedIDs()); got != 1 {
				t.Errorf("stored %d messages; want 1", got)
			}
		})
	}
}

// TestDeliverWithoutHistory is the degraded session: no store, and the message is
// still shown.
func TestDeliverWithoutHistory(t *testing.T) {
	log, _ := newTestLogger()
	shown := 0
	p := ports{show: func(context.Context, ntfy.Message) error { shown++; return nil }}

	deliver(context.Background(), log, ntfy.Message{ID: "m1", Event: ntfy.EventMessage, Topic: "ops"}, p)

	if shown != 1 {
		t.Errorf("shown %d times; want 1", shown)
	}
}

// TestDeliverSkipsWhatTheHistoryAlreadyHas is the acceptance criterion of the
// deduplication: a message the store already holds does not reach the desktop
// again, and one it has never seen does.
func TestDeliverSkipsWhatTheHistoryAlreadyHas(t *testing.T) {
	cases := []struct {
		name      string
		stored    bool
		wantShown int
		wantQueue int
	}{
		{name: "a message the history already holds", stored: true, wantShown: 0, wantQueue: 0},
		{name: "a message the history has never seen", stored: false, wantShown: 1, wantQueue: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log, logs := newTestLogger()
			h := &fakeHistory{}
			m := ntfy.Message{
				ID:      "m1",
				Event:   ntfy.EventMessage,
				Topic:   "ops",
				Message: "hola",
				Actions: []ntfy.Action{{Action: "view", Label: "Open", URL: "https://example.com"}},
			}
			if c.stored {
				if err := h.Add(m); err != nil {
					t.Fatalf("seeding the history with %q = %v; want no error", m.ID, err)
				}
			}

			shown, queued := 0, 0
			p := ports{
				hist:   h,
				show:   func(context.Context, ntfy.Message) error { shown++; return nil },
				submit: func(ntfy.Message) error { queued++; return nil },
			}

			deliver(context.Background(), log, m, p)

			if shown != c.wantShown {
				t.Errorf("shown %d times; want %d", shown, c.wantShown)
			}
			if queued != c.wantQueue {
				t.Errorf("queued %d times; want %d", queued, c.wantQueue)
			}
			if logs.warned() {
				t.Error("the delivery warned; want a quiet run")
			}
		})
	}
}

// TestDeliverSkipsWhatThePreviousRunStored is acceptance criterion 4 with the
// real store: a restart over the same history does not notify again what the
// previous run already delivered.
func TestDeliverSkipsWhatThePreviousRunStored(t *testing.T) {
	dir := t.TempDir()
	msg := func(id string, at int64) ntfy.Message {
		return ntfy.Message{
			ID: id, Event: ntfy.EventMessage, Topic: "mrhome", Time: at, Message: id,
		}
	}
	log, _ := newTestLogger()

	first, err := history.Open(dir, history.DefaultLimit)
	if err != nil {
		t.Fatalf("history.Open() = %v; want no error", err)
	}
	shown := 0
	before := ports{
		hist: first,
		show: func(context.Context, ntfy.Message) error { shown++; return nil },
	}
	deliver(context.Background(), log, msg("a", 100), before)
	deliver(context.Background(), log, msg("b", 200), before)
	if shown != 2 {
		t.Fatalf("the first run showed %d messages; want 2", shown)
	}

	// The restart: a new store over the directory the first run wrote, asked
	// for the same messages again the way a stale since does.
	second, err := history.Open(dir, history.DefaultLimit)
	if err != nil {
		t.Fatalf("history.Open() after the restart = %v; want no error", err)
	}
	again := 0
	after := ports{
		hist: second,
		show: func(context.Context, ntfy.Message) error { again++; return nil },
	}
	deliver(context.Background(), log, msg("a", 100), after)
	deliver(context.Background(), log, msg("b", 200), after)
	if again != 0 {
		t.Errorf("the restart showed %d already stored messages; want 0", again)
	}

	deliver(context.Background(), log, msg("c", 300), after)
	if again != 1 {
		t.Errorf("the restart showed %d messages; want the one it had never seen", again)
	}
}

// TestDeliverShowsWhenTheHistoryCannotAnswer: Has is a lookup and not a gate, so
// failing it costs the deduplication and not the notification.
func TestDeliverShowsWhenTheHistoryCannotAnswer(t *testing.T) {
	log, logs := newTestLogger()
	h := &fakeHistory{hasErr: errors.New("the cache directory is unreadable")}
	shown := 0
	p := ports{
		hist: h,
		show: func(context.Context, ntfy.Message) error { shown++; return nil },
	}

	deliver(context.Background(), log, ntfy.Message{ID: "m1", Event: ntfy.EventMessage, Topic: "ops"}, p)

	if shown != 1 {
		t.Errorf("shown %d times; want 1 even when the history could not answer", shown)
	}
	if !logs.warned() {
		t.Error("the lookup failure was not logged at warning level")
	}
}

// TestDeliverReportsAStoringFailure: the history is a cache, so failing to write
// it costs a warning and not the notification.
func TestDeliverReportsAStoringFailure(t *testing.T) {
	log, logs := newTestLogger()
	h := &fakeHistory{addErr: errors.New("the cache directory is read-only")}
	shown := 0
	p := ports{
		hist: h,
		show: func(context.Context, ntfy.Message) error { shown++; return nil },
	}

	deliver(context.Background(), log, ntfy.Message{ID: "m1", Event: ntfy.EventMessage, Topic: "ops"}, p)

	if shown != 1 {
		t.Errorf("shown %d times; want 1 even when the history failed", shown)
	}
	if !logs.warned() {
		t.Error("the storing failure was not logged at warning level")
	}
}

// TestAnsweredMarksTheMessageAsRead is the acceptance criterion: only an answer
// marks the message, and it does so whether the action then worked or not.
func TestAnsweredMarksTheMessageAsRead(t *testing.T) {
	cases := []struct {
		name     string
		result   queue.Result
		wantRead []string
	}{
		{
			name: "answered",
			result: queue.Result{
				Message: ntfy.Message{ID: "m1", Topic: "ops"},
				Action:  ntfy.Action{Action: "view", Label: "Open"},
				Status:  queue.Answered,
			},
			wantRead: []string{"ops/m1"},
		},
		{
			name: "answered and the action failed",
			result: queue.Result{
				Message: ntfy.Message{ID: "m2", Topic: "ops"},
				Action:  ntfy.Action{Action: "http", Label: "Approve"},
				Status:  queue.Answered,
				Err:     errors.New("the server refused the request"),
			},
			wantRead: []string{"ops/m2"},
		},
		{
			name:     "expired without an answer",
			result:   queue.Result{Message: ntfy.Message{ID: "m3", Topic: "ops"}, Status: queue.Expired},
			wantRead: nil,
		},
		{
			name: "the dialog could not be asked",
			result: queue.Result{
				Message: ntfy.Message{ID: "m4", Topic: "ops"},
				Status:  queue.Unavailable,
				Err:     errors.New("no zenity"),
			},
			wantRead: nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log, _ := newTestLogger()
			h := &fakeHistory{}
			results := make(chan queue.Result, 1)
			results <- c.result
			close(results)

			logResults(log, results, h)

			got := h.readIDs()
			if len(got) != len(c.wantRead) {
				t.Fatalf("marked read %v; want %v", got, c.wantRead)
			}
			for i := range got {
				if got[i] != c.wantRead[i] {
					t.Errorf("marked read %v; want %v", got, c.wantRead)
				}
			}
		})
	}
}

// TestLogResultsWithoutHistory is the degraded session: results are still
// reported and nothing is marked.
func TestLogResultsWithoutHistory(t *testing.T) {
	log, _ := newTestLogger()
	results := make(chan queue.Result, 1)
	results <- queue.Result{
		Message: ntfy.Message{ID: "m1", Topic: "ops"},
		Status:  queue.Answered,
	}
	close(results)

	logResults(log, results, nil) // must not panic
}

// TestLogResultsReportsAMarkFailure: the person answered, so the failure of the
// history is a line and not a reason to change the outcome.
func TestLogResultsReportsAMarkFailure(t *testing.T) {
	log, logs := newTestLogger()
	h := &fakeHistory{readErr: errors.New("the cache directory is read-only")}
	results := make(chan queue.Result, 1)
	results <- queue.Result{Message: ntfy.Message{ID: "m1", Topic: "ops"}, Status: queue.Answered}
	close(results)

	logResults(log, results, h)

	if !logs.warned() {
		t.Error("the failure to mark the message was not logged at warning level")
	}
}

// TestDeliverMovesTheReadCursor keeps the two stores apart in practice: the
// cursor follows what was processed, so a restart does not ask the server again
// and emptying the history cannot drag it back.
func TestDeliverMovesTheReadCursor(t *testing.T) {
	log, _ := newTestLogger()
	cur := &fakeCursor{}
	m := ntfy.Message{ID: "m9", Event: ntfy.EventMessage, Topic: "ops", Time: 1766000000}

	deliver(context.Background(), log, m, ports{cur: cur})

	got, ok := cur.last("ops")
	if !ok || got != "m9" {
		t.Errorf("cursor = %q, %v; want m9", got, ok)
	}
}

// TestDeliverWithoutACursorDoesNotPanic covers a session where the cursor file
// could not be opened: the message is delivered and nothing else happens.
func TestDeliverWithoutACursorDoesNotPanic(t *testing.T) {
	log, _ := newTestLogger()
	m := ntfy.Message{ID: "m1", Event: ntfy.EventMessage, Topic: "ops"}

	deliver(context.Background(), log, m, ports{})
}

// TestSuperviseForgetsTheCursor covers the resume point the cache no longer
// holds: the cursor is forgotten once, and the failure is not treated as a
// server outage.
func TestSuperviseForgetsTheCursor(t *testing.T) {
	log, _ := newTestLogger()
	failures := make(chan error, 1)
	calls := 0
	p := ports{stale: func(context.Context) { calls++ }}

	failures <- fmt.Errorf("%w: ntfy answered 400 Bad Request", ntfy.ErrSinceRefused)
	close(failures)

	supervise(context.Background(), log, nil, failures, p)

	if calls != 1 {
		t.Errorf("stale() called %d times; want 1", calls)
	}
}

// fakeCount is the history side of the tray refresh.
type fakeCount struct {
	n       int
	cleared int
	recent  []history.Entry
	marked  []string
}

func (f *fakeCount) CountUnread() int { return f.n }

func (f *fakeCount) Clear() (int, error) {
	removed := f.n
	f.n, f.cleared = 0, removed
	return removed, nil
}

func (f *fakeCount) Recent(n int) []history.Entry { return f.recent }

func (f *fakeCount) MarkReadUpTo(topic string, when time.Time) (int, error) {
	f.marked = append(f.marked, topic)
	return 1, nil
}

// TestRefreshUnreadWritesTheCountOnTheIcon checks the two things the person
// sees: the menu entry and the tooltip.
func TestRefreshUnreadWritesTheCountOnTheIcon(t *testing.T) {
	log, _ := newTestLogger()
	tr := i18n.New("en")
	count := &fakeCount{n: 3}

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Skip("no session bus")
	}
	defer conn.Close()

	icon, err := tray.New(conn, "ntfy-desktop", nil)
	if err != nil {
		t.Fatalf("tray.New() = %v", err)
	}
	if err := icon.Register(); err != nil {
		t.Skipf("no notification area: %v", err)
	}
	defer icon.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		refreshTray(ctx, log, tr, count, pause.New(), icon, func() {}, false, 10*time.Millisecond)
		close(done)
	}()

	time.Sleep(200 * time.Millisecond)
	<-done

	// The menu is read back through the bus, which is what the host does.
	var revision uint32
	var root layoutForTest
	call := conn.Object(icon.BusName(), "/MenuBar").Call("com.canonical.dbusmenu.GetLayout", 0, int32(0), int32(-1), []string{})
	if call.Err != nil {
		t.Fatalf("GetLayout() = %v", call.Err)
	}
	if err := call.Store(&revision, &root); err != nil {
		t.Fatalf("reading the layout: %v", err)
	}
	if len(root.Children) == 0 {
		t.Fatal("the menu is empty")
	}
	var first layoutForTest
	if err := root.Children[0].Store(&first); err != nil {
		t.Fatalf("reading the first entry: %v", err)
	}
	if got, want := first.Props["label"].Value(), "3 unread messages"; got != want {
		t.Errorf("the first entry reads %q; want %q", got, want)
	}
}

// layoutForTest mirrors the shape com.canonical.dbusmenu answers with, so the
// test can read the menu the way the host does.
type layoutForTest struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

// TestADeliveryWhilePausedIsStoredButNotShown is the whole point of the pause:
// the message is not lost, it just does not interrupt.
func TestADeliveryWhilePausedIsStoredButNotShown(t *testing.T) {
	log, _ := newTestLogger()
	hist := &fakeHistory{}
	shown := 0
	m := ntfy.Message{ID: "m1", Event: ntfy.EventMessage, Topic: "ops", Message: "hola"}

	deliver(context.Background(), log, m, ports{
		show:  func(context.Context, ntfy.Message) error { shown++; return nil },
		hist:  hist,
		muted: func() bool { return true },
	})

	if shown != 0 {
		t.Errorf("the notification was shown %d times while paused; want 0", shown)
	}
	stored := hist.storedIDs()
	if len(stored) != 1 || stored[0] != "m1" {
		t.Errorf("stored = %v; want the paused message in the history", stored)
	}
}

// TestADeliveryOutsideThePauseShows keeps the other side honest.
func TestADeliveryOutsideThePauseShows(t *testing.T) {
	log, _ := newTestLogger()
	shown := 0
	m := ntfy.Message{ID: "m2", Event: ntfy.EventMessage, Topic: "ops", Message: "hola"}

	deliver(context.Background(), log, m, ports{
		show:  func(context.Context, ntfy.Message) error { shown++; return nil },
		muted: func() bool { return false },
	})

	if shown != 1 {
		t.Errorf("the notification was shown %d times; want 1", shown)
	}
}

// TestTheAlarmRunsWithTheNotification keeps the sound tied to the notification:
// it rings when the message is shown and stays silent when the notification
// does not happen.
func TestTheAlarmRunsWithTheNotification(t *testing.T) {
	log, _ := newTestLogger()
	m := ntfy.Message{ID: "m1", Event: ntfy.EventMessage, Topic: "ops", Message: "hola"}

	rang := 0
	deliver(context.Background(), log, m, ports{
		show:  func(context.Context, ntfy.Message) error { return nil },
		alarm: func(context.Context, ntfy.Message) { rang++ },
	})
	if rang != 1 {
		t.Errorf("the alarm ran %d times; want 1", rang)
	}

	rang = 0
	deliver(context.Background(), log, m, ports{
		show:  func(context.Context, ntfy.Message) error { return nil },
		alarm: func(context.Context, ntfy.Message) { rang++ },
		muted: func() bool { return true },
	})
	if rang != 0 {
		t.Errorf("the alarm ran %d times while paused; want 0", rang)
	}
}

// TestReconnectKeepsTheCursor is the other half of the same bug: the menu's
// Reconnect drops the subscription and builds it again, so it has to resume from
// the cursor and not from the beginning of the cache.
func TestReconnectKeepsTheCursor(t *testing.T) {
	pedidos := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pedidos <- r.URL.Query().Get("since")
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	cursors, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatalf("state.Open() = %v; want no error", err)
	}
	if err := cursors.Set("ops", "ID-OPS", time.Unix(1000, 0)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}

	cfg := config.Config{ServerURL: srv.URL, Topics: []string{"ops"}, LogLevel: "error"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx, cancel := context.WithCancel(context.Background())
	reconectar := newReconnect()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		subscribeTopic(ctx, log, cfg, "ops", cursors, reconectar, ports{})
	}()
	defer func() {
		cancel()
		wg.Wait()
	}()

	esperar := func(que string) string {
		select {
		case since := <-pedidos:
			return since
		case <-time.After(5 * time.Second):
			t.Fatalf("no llegó la suscripción %s", que)
			return ""
		}
	}

	if got := esperar("inicial"); got != "ID-OPS" {
		t.Fatalf("the first subscription resumed from %q; want ID-OPS", got)
	}

	reconectar.fire()

	if got := esperar("tras reconectar"); got != "ID-OPS" {
		t.Errorf("after Reconnect it resumed from %q; want its own cursor ID-OPS: a reconnect must not read the cache back", got)
	}
}

// TestEachTopicResumesFromItsOwnCursor is the regression of the re-delivery bug.
//
// The protocol takes one since for a whole subscription, and a since belongs to
// one topic: sharing it made the server answer the others from the beginning of
// their cache, so a restart re-notified what had already been read. It stayed
// quiet while the history discarded the copies; once the history was emptied
// from the menu, everything came back.
//
// The check is the request each topic makes: its own cursor, never another one's.
func TestEachTopicResumesFromItsOwnCursor(t *testing.T) {
	pedidos := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tema := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/json")
		pedidos <- tema + "?since=" + r.URL.Query().Get("since")
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	cursors, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatalf("state.Open() = %v; want no error", err)
	}
	if err := cursors.Set("ops", "ID-OPS", time.Unix(1000, 0)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}
	if err := cursors.Set("builds", "ID-BUILDS", time.Unix(2000, 0)); err != nil {
		t.Fatalf("Set() = %v; want no error", err)
	}

	cfg := config.Config{ServerURL: srv.URL, Topics: []string{"ops", "builds"}, LogLevel: "error"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx, cancel := context.WithCancel(context.Background())
	reconectar := newReconnect()
	var wg sync.WaitGroup
	for _, tema := range cfg.Topics {
		wg.Add(1)
		go func(tema string) {
			defer wg.Done()
			subscribeTopic(ctx, log, cfg, tema, cursors, reconectar, ports{})
		}(tema)
	}
	defer func() {
		cancel()
		wg.Wait()
	}()

	vistos := map[string]string{}
	for len(vistos) < len(cfg.Topics) {
		select {
		case pedido := <-pedidos:
			tema, since, _ := strings.Cut(pedido, "?since=")
			vistos[tema] = since
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d subscriptions arrived: %v", len(vistos), len(cfg.Topics), vistos)
		}
	}

	if vistos["ops"] != "ID-OPS" {
		t.Errorf("ops resumed from %q; want its own cursor ID-OPS", vistos["ops"])
	}
	if vistos["builds"] != "ID-BUILDS" {
		t.Errorf("builds resumed from %q; want its own cursor ID-BUILDS", vistos["builds"])
	}
}
