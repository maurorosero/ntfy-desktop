// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/maurorosero/ntfy-desktop/internal/action"
	"github.com/maurorosero/ntfy-desktop/internal/config"
	"github.com/maurorosero/ntfy-desktop/internal/dialog"
	"github.com/maurorosero/ntfy-desktop/internal/history"
	"github.com/maurorosero/ntfy-desktop/internal/i18n"
	"github.com/maurorosero/ntfy-desktop/internal/notify"
	"github.com/maurorosero/ntfy-desktop/internal/ntfy"
	"github.com/maurorosero/ntfy-desktop/internal/pause"
	"github.com/maurorosero/ntfy-desktop/internal/platform"
	"github.com/maurorosero/ntfy-desktop/internal/queue"
	"github.com/maurorosero/ntfy-desktop/internal/service"
	"github.com/maurorosero/ntfy-desktop/internal/sound"
	"github.com/maurorosero/ntfy-desktop/internal/state"
	"github.com/maurorosero/ntfy-desktop/internal/tray"
)

// recorder is the history the daemon writes. It is declared here, where it is
// used, and internal/history is the implementation. Has is what lets deliver
// tell a message that is new from one the server sent again: the subscription
// resumes from a single since for every topic, so re-reading is normal.
type recorder interface {
	Add(m ntfy.Message) error
	Has(topic, id string) (bool, error)
	MarkRead(topic, id string) error
}

// counter is the part of the history the tray reads: how many messages are
// waiting. It is an interface so the refresh can be tested without a file.
type counter interface {
	CountUnread() int
	Clear() (int, error)
	Recent(n int) []history.Entry
	MarkReadUpTo(topic string, when time.Time) (int, error)
}

// cursor is the part of the read state that tells a subscription where to
// start. It is not the history: the messages can be emptied without moving it,
// which is the whole point of keeping the two apart.
type cursor interface {
	Set(topic, id string, when time.Time) error
	Forget(topic string) error
	// Delivered and MarkDelivered are what keeps a message from being shown twice
	// even after the person clears the history: the history is theirs to empty,
	// this record is not.
	Delivered(topic, id string) bool
	MarkDelivered(topic, id string) error
}

// ports are what the supervisor reaches: the notification of the desktop, the
// decision queue and the history. A nil field is a piece this session does not
// have, and the daemon keeps working without it.
type ports struct {
	show   func(context.Context, ntfy.Message) error
	submit func(ntfy.Message) error
	hist   recorder
	cur    cursor
	stale  func(context.Context)
	// muted is the pause: a silenced client still stores the message and still
	// moves the cursor, it just does not interrupt.
	muted func() bool
	// alarm is the sound of one message, chosen by priority. It runs with the
	// notification and stops with it.
	alarm func(context.Context, ntfy.Message)
	// resume is how far the topic had been read when this subscription started.
	// The server answers a since it cannot resolve from the beginning of its
	// cache, and those messages are not new: they are here to be dropped.
	resume time.Time
}

// runDaemon is the command the service unit starts: it reads the configuration,
// subscribes to the topic and stays alive until ctx is cancelled.
func runDaemon(ctx context.Context, opts options, env platform.Env, tr *i18n.Translator, stderr io.Writer) int {
	path, err := config.DefaultPath()
	if err != nil {
		newLogger(stderr, opts.level).Error("cannot locate the configuration", "error", err)
		return 1
	}
	cfg, err := config.Load(path)
	if err != nil {
		reportConfigError(newLogger(stderr, opts.level), tr, path, err)
		return 1
	}

	// The flag wins over the file: it is the one the operator wrote last, in the
	// unit or in the terminal.
	level := opts.level
	if !opts.levelSet {
		if fromFile, ok := parseLevel(cfg.LogLevel); ok {
			level = fromFile
		}
	}
	log := newLogger(stderr, level)

	log.Info("subscribing",
		"config", path, "server", cfg.ServerURL, "topics", strings.Join(cfg.Topics, ","),
		"auth", cfg.AuthMode().String(), "log_level", level.String())

	serve(ctx, log, tr, env, *cfg)

	log.Info("stopped")
	return 0
}

// serve runs the subscription, the notifications, the decision queue and the
// history until ctx is cancelled, and waits for everything it started before
// returning: a dialog that was open is killed with its context, never left
// behind.
func serve(ctx context.Context, log *slog.Logger, tr *i18n.Translator, env platform.Env, cfg config.Config) {
	// The history is a cache of what the person missed, so a cache directory
	// that cannot be used costs the feature and not the program.
	store := openHistory(log)

	// A nil recorder and a nil *history.Store are two different things: the
	// interface only becomes "no history" once the pointer has been checked.
	var hist recorder
	if store != nil {
		hist = store
	}

	// The session bus is not always there (a session started without one, a
	// connection refused): the program then keeps answering decisions instead of
	// dying on a retry loop.
	var notifier notify.Notifier
	var opts []notify.Option
	if hist != nil {
		// The click of a notification marks its message as read: the notifier
		// runs it on its own goroutine, before it opens the link.
		click := hist
		opts = append(opts, notify.WithClick(func(m ntfy.Message) error {
			return click.MarkRead(m.Topic, m.ID)
		}))
	}
	if cfg.WantsHint() {
		name := cfg.SoundPath()
		if name == "" {
			name = "message-new-instant"
		}
		opts = append(opts, notify.WithSound(name))
	}
	bus, err := notify.New(log, tr, opts...)
	if err != nil {
		log.Error("running without notifications", "error", err)
	} else {
		notifier = bus
	}

	runCtx, cancel := context.WithCancel(ctx)

	// The icon is the only way to reach the client without a terminal, so it is
	// started with the subscription and taken out when it ends.
	gate := pause.New()

	// Five seconds between sounds: a burst of fifty messages must not be a burst
	// of fifty alarms.
	alarm := sound.New(cfg.SoundPath(), 5*time.Second)

	// Reconnecting is dropping the subscription and asking again, not restarting
	// the service: the cursor is re-read from disk, so a change made while the
	// client was running takes effect on the spot.
	// A client started from a terminal has no service to restart, so the menu
	// offers the entry only when systemd is actually running it.
	serviceActive := service.Active(runCtx, service.RunnerFunc)
	if serviceActive {
		log.Info("running as a user service", "unit", service.Unit)
	}

	// Every topic has its own subscription, so a reconnect is a broadcast: a
	// plain channel would wake only one of them.
	reconnect := newReconnect()
	requestReconnect := reconnect.fire

	trayIcon, stopTray := startTray(runCtx, log, tr, cancel)
	defer stopTray()

	// The count is read from the history and written on the icon every couple of
	// seconds instead of on every message: a burst of fifty would otherwise be
	// fifty menu rewrites, and nobody reads faster than that.
	if trayIcon != nil && store != nil {
		go refreshTray(runCtx, log, tr, store, gate, trayIcon, requestReconnect, serviceActive, 2*time.Second)
	}
	var wg sync.WaitGroup

	// Cancelling first, then waiting, then closing the session bus: the order is
	// the guarantee that nothing draws or answers after the connection is gone.
	defer func() {
		cancel()
		wg.Wait()
		if bus != nil {
			if err := bus.Close(); err != nil {
				log.Warn("closing the notification service", "error", err)
			}
		}
	}()

	// The subscription resumes from the cursor, not from the history: emptying
	// the messages must not make the client read back what was already seen.
	cursors := openState(log)
	adoptHistory(cursors, store, cfg.Topics, log)

	// Without a dialog tool the messages are still shown; the decisions they
	// carry are logged instead of asked, because there is nowhere to ask them.
	var submit func(ntfy.Message) error
	decider, err := dialog.New(env.DialogTool, tr)
	if err != nil {
		log.Warn("no desktop dialog: decisions will not be asked", "error", err)
	} else {
		q := queue.New(decider, action.New(), queue.DefaultTTL).WithSettle(queue.SettleWindow)
		wg.Add(2)
		go func() {
			defer wg.Done()
			q.Run(runCtx)
		}()
		go func() {
			defer wg.Done()
			logResults(log, q.Results(), hist)
		}()
		submit = q.Submit
	}

	var show func(context.Context, ntfy.Message) error
	if notifier != nil {
		show = notifier.Show
	}

	// The cursor can point at a message the server no longer caches (48 h here).
	// When that happens the client is told, forgets the cursor so the next start
	// does not ask again, and says it once instead of once per retry.
	stale := func(ctx context.Context) {
		if cursors == nil {
			return
		}
		for _, topic := range cfg.Topics {
			if err := cursors.Forget(topic); err != nil {
				log.Warn("forgetting the read cursor", "topic", topic, "error", err)
			}
		}
		log.Warn("the server cache no longer holds the resume point; starting from now")
		if notifier == nil || len(cfg.Topics) == 0 {
			return
		}
		note := ntfy.Message{
			Event:   ntfy.EventMessage,
			Topic:   cfg.Topics[0],
			Title:   tr.T("Resuming from now"),
			Message: tr.T("The messages this client was resuming from are no longer on the server. What arrives from now on will be shown."),
		}
		if err := notifier.Show(ctx, note); err != nil {
			log.Warn("showing the notice about the resume point", "error", err)
		}
	}

	// One subscription per topic. The protocol takes a single since for a whole
	// subscription, and a since belongs to one topic: sharing it makes the server
	// answer the others from the beginning of their cache, which re-notified what
	// had already been read — the more so once the history was emptied.
	p := ports{show: show, submit: submit, hist: hist, cur: cursors, stale: stale, muted: gate.Muted, alarm: ring(log, cfg, alarm)}
	var subs sync.WaitGroup
	for _, topic := range cfg.Topics {
		subs.Add(1)
		go func(topic string) {
			defer subs.Done()
			subscribeTopic(runCtx, log, cfg, topic, cursors, reconnect, p)
		}(topic)
	}
	subs.Wait()
}

// subscribeTopic keeps one topic subscribed, from its own cursor, until ctx ends.
//
// Each pass is one subscription: the client is built again with the cursor as it
// is on disk now, which is what makes a reconnect worth anything. The loop ends
// only when the program does.
func subscribeTopic(
	ctx context.Context,
	log *slog.Logger,
	cfg config.Config,
	topic string,
	cursors *state.Store,
	reconnect *reconnect,
	p ports,
) {
	solo := cfg
	solo.Topics = []string{topic}

	for {
		since := ""
		mio := p
		mio.resume = time.Time{}
		if cursors != nil {
			since = cursors.Resume(solo.Topics)
			if since != "" {
				// What was already read is the line this connection must not cross
				// back over, however the server answers.
				if cuando, ok := cursors.Time(topic); ok {
					mio.resume = cuando
				}
			}
		}
		if since != "" {
			log.Info("resuming the subscription from the read cursor", "topic", topic, "since", since)
		}

		subCtx, stopSub := context.WithCancel(ctx)
		reconectando := make(chan struct{})
		go func() {
			defer close(reconectando)
			select {
			case <-reconnect.pending():
				log.Info("reconnecting the subscription", "topic", topic)
			case <-subCtx.Done():
			}
			stopSub()
		}()

		client := ntfy.New(solo, ntfy.WithSince(since))
		msgs, failures := client.Subscribe(subCtx)
		supervise(subCtx, log, msgs, failures, mio)
		stopSub()
		<-reconectando

		if ctx.Err() != nil {
			return
		}
	}
}

// reconnect is the tray's reconnect order, which every subscription has to hear.
// A plain channel wakes one receiver; this one wakes them all and leaves a fresh
// channel behind for the next order.
type reconnect struct {
	mu sync.Mutex
	ch chan struct{}
}

func newReconnect() *reconnect {
	return &reconnect{ch: make(chan struct{})}
}

// pending is the channel that closes when a reconnect is asked for.
func (r *reconnect) pending() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ch
}

// fire wakes every subscription waiting on pending.
func (r *reconnect) fire() {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.ch)
	r.ch = make(chan struct{})
}

// openHistory opens the store under the user's cache directory. A store that
// cannot be opened is reported and returns nil: the daemon then notifies and
// answers without a history instead of refusing to start.
func openHistory(log *slog.Logger) *history.Store {
	dir, err := history.DefaultDir()
	if err != nil {
		log.Error("running without history", "error", err)
		return nil
	}
	store, err := history.Open(dir, history.DefaultLimit)
	if err != nil {
		log.Error("running without history", "path", dir, "error", err)
		return nil
	}
	// A file that is not a history is already out of the way: say so and go on
	// with what is left.
	for _, warning := range store.Warnings() {
		log.Warn("a stored history was discarded", "error", warning)
	}
	log.Info("history open", "path", dir)
	return store
}

// startTray puts the client in the notification area and returns how to take it
// out again.
//
// A session without a notification area is not an error worth stopping for: the
// client keeps notifying, and only the icon is missing. That is the difference
// between a desktop that hosts StatusNotifierItem and one that does not.
func startTray(ctx context.Context, log *slog.Logger, tr *i18n.Translator, quit func()) (*tray.Icon, func()) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		log.Info("running without a tray icon", "reason", "no session bus")
		return nil, func() {}
	}

	icon, err := tray.New(conn, tr.T("ntfy-desktop"), []tray.Item{
		{ID: 1, Label: tr.T("Watching for messages"), Enabled: false},
		{ID: 2, Separator: true},
		{ID: 3, Label: tr.T("Quit"), Enabled: true, OnClick: quit},
	})
	if err != nil {
		log.Warn("running without a tray icon", "error", err)
		conn.Close()
		return nil, func() {}
	}
	if err := icon.Register(); err != nil {
		// The bus answered but nobody is listening: a bare session or a desktop
		// without an indicator host.
		log.Info("running without a tray icon", "reason", err)
		icon.Close()
		conn.Close()
		return nil, func() {}
	}
	icon.SetQuit(quit)
	log.Info("tray icon registered", "name", icon.BusName())

	return icon, func() {
		icon.Close()
		conn.Close()
	}
}

// openState opens the read cursors under the user's cache directory. Without
// them the daemon still works: it resumes live instead of refusing to start.
func openState(log *slog.Logger) *state.Store {
	dir, err := state.DefaultDir()
	if err != nil {
		log.Error("running without a read cursor", "error", err)
		return nil
	}
	st, err := state.Open(dir)
	if err != nil {
		log.Error("running without a read cursor", "path", dir, "error", err)
		return nil
	}
	for _, warning := range st.Warnings() {
		log.Warn("a stored read cursor was discarded", "error", warning)
	}
	log.Info("read cursor open", "path", st.Path())
	return st
}

// adoptHistory seeds the cursor from what the history already holds, topic by
// topic and only when the cursor has nothing.
//
// A client that ran before the cursor existed would otherwise resume live and
// skip what it never saw. Seeding once is enough: from then on the cursor moves
// with what arrives, and the history can be emptied without dragging it back.
func adoptHistory(st *state.Store, store *history.Store, topics []string, log *slog.Logger) {
	if st == nil || store == nil {
		return
	}
	for _, topic := range topics {
		// Lo que el historial ya tiene se entregó antes de esta versión: marcarlo
		// evita que el primer arranque lo vuelva a mostrar si el servidor lo reenvía.
		for _, e := range store.List(history.Filter{Topic: topic, Limit: 200}) {
			if err := st.MarkDelivered(topic, e.ID); err != nil {
				log.Warn("recording the history as delivered", "topic", topic, "error", err)
				break
			}
		}

		if _, ok := st.Last(topic); ok {
			continue
		}
		entry, ok := store.Latest(topic)
		if !ok {
			continue
		}
		if err := st.Set(topic, entry.ID, entry.Time); err != nil {
			log.Warn("seeding the read cursor from the history", "topic", topic, "error", err)
			continue
		}
		log.Info("read cursor seeded from the history", "topic", topic, "since", entry.ID)
	}
}

// supervise drains the subscription until ctx ends. Both channels are closed by
// the client when it gives up, so a nil channel is one that will never speak
// again and the loop ends when there is nothing left to read.
func supervise(
	ctx context.Context,
	log *slog.Logger,
	msgs <-chan ntfy.Message,
	failures <-chan error,
	p ports,
) {
	for msgs != nil || failures != nil {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case err, ok := <-failures:
			if !ok {
				failures = nil
				continue
			}
			// The client retries on its own: this is a note, not a reason to stop.
			log.Warn("the subscription failed, retrying", "error", err)
			// A resume point the cache no longer holds is answered here, once:
			// forget it so the next start does not ask again, and say so.
			if errors.Is(err, ntfy.ErrSinceRefused) && p.stale != nil {
				p.stale(ctx)
			}
		case m, ok := <-msgs:
			if !ok {
				msgs = nil
				continue
			}
			deliver(ctx, log, m, p)
		}
	}
}

// deliver records one message in the history and shows it; when it asks
// something this client can run, it hands it to the queue too. A message the
// history already holds is not shown again: the subscription resumes from one
// since for every topic, so a restart re-reads messages that were already
// delivered and read. A failure in any step is logged: one notification that
// could not be drawn does not stop the subscription.
func deliver(ctx context.Context, log *slog.Logger, m ntfy.Message, p ports) {
	if !m.IsMessage() {
		// Open, keepalive and the rest are not messages: the history is for what
		// a person could have read.
		log.Debug("event without a message", "event", m.Event)
		return
	}
	// A message already handed over is not handed over again. ntfy answers a since
	// with everything sharing its second, and with the whole topic when it cannot
	// resolve the id at all: both come back looking new.
	if p.cur != nil && p.cur.Delivered(m.Topic, m.ID) {
		log.Debug("message already delivered, dropped", "message", m.ID, "topic", m.Topic)
		return
	}
	// A message older than the cursor was read before this connection started. The
	// server sends them when the since it was given is not in its cache, and showing
	// them would make every reconnect look like a fresh start.
	if !p.resume.IsZero() && time.Unix(m.Time, 0).Before(p.resume) {
		log.Debug("message before the cursor, dropped", "message", m.ID, "topic", m.Topic)
		return
	}

	// The history comes first, so a message is remembered even when the desktop
	// refuses to draw it or nobody answers it.
	already := false
	if p.hist != nil {
		// A history that cannot answer costs the deduplication and not the
		// notification: the message is delivered as if it were new.
		seen, err := p.hist.Has(m.Topic, m.ID)
		switch {
		case err != nil:
			log.Warn("asking the history about the message", "message", m.ID, "error", err)
		default:
			already = seen
		}
		if err := p.hist.Add(m); err != nil {
			log.Warn("storing the message in the history", "message", m.ID, "error", err)
		}
	}

	// The cursor follows what was processed, not what was read one by one: it
	// is the point the subscription resumes from. Advancing it here means a
	// restart does not ask the server for what this client already delivered,
	// and emptying the history later cannot drag it back.
	if p.cur != nil {
		if err := p.cur.Set(m.Topic, m.ID, time.Unix(m.Time, 0)); err != nil {
			log.Warn("moving the read cursor", "message", m.ID, "error", err)
		}
		if err := p.cur.MarkDelivered(m.Topic, m.ID); err != nil {
			log.Warn("recording the message as delivered", "message", m.ID, "error", err)
		}
	}

	if already {
		// Showing it again is the interruption this guards against, and asking
		// its decision again would be the same one with a dialog.
		log.Debug("the message is already in the history", "message", m.ID, "topic", m.Topic)
		return
	}

	if p.muted != nil && p.muted() {
		log.Debug("notification silenced by the pause", "message", m.ID)
	} else if p.show != nil {
		// A cancelled context is the program stopping, not a failure worth a line.
		if err := p.show(ctx, m); err != nil && ctx.Err() == nil {
			log.Warn("showing the notification", "message", m.ID, "error", err)
		}
		// The sound follows the notification it belongs to: no notification, no
		// sound, and a paused client is silent by the branch above.
		if p.alarm != nil {
			p.alarm(ctx, m)
		}
	}

	if len(m.Actions) == 0 {
		return
	}
	if p.submit == nil {
		log.Debug("the message asks a decision and there is no dialog tool", "message", m.ID)
		return
	}
	if err := p.submit(m); err != nil {
		if errors.Is(err, queue.ErrNoActions) {
			log.Debug("the message carries no action this client can run", "message", m.ID)
			return
		}
		log.Warn("queueing the decision", "message", m.ID, "error", err)
	}
}

// logResults reports what happened to every request the queue asked, until the
// channel closes with the queue. An answered message is marked as read: the
// person saw it and chose, even when the action itself then failed.
func logResults(log *slog.Logger, results <-chan queue.Result, hist recorder) {
	for r := range results {
		switch r.Status {
		case queue.Answered:
			if hist != nil {
				if err := hist.MarkRead(r.Message.Topic, r.Message.ID); err != nil {
					log.Warn("marking the answered message as read",
						"message", r.Message.ID, "error", err)
				}
			}
			if r.Err != nil {
				log.Warn("the chosen action failed",
					"message", r.Message.ID, "action", action.Label(r.Action), "error", r.Err)
				continue
			}
			log.Info("action run", "message", r.Message.ID, "action", action.Label(r.Action))
		case queue.Expired:
			log.Info("decision expired without an answer", "message", r.Message.ID)
		case queue.Unavailable:
			log.Warn("the decision could not be asked", "message", r.Message.ID, "error", r.Err)
		default:
			log.Warn("unknown result", "message", r.Message.ID, "status", r.Status.String())
		}
	}
}

// trayState is what the menu is built from: the number waiting, whether the
// notifications are silenced, whether a destructive action waits for a second
// click, and the messages the menu can offer.
type trayState struct {
	unread  int
	paused  bool
	until   time.Time
	confirm bool // the person asked to clear and has not answered yet
	recent  []history.Entry
}

// key is what has to change for the menu to be rebuilt.
func (s trayState) key() string {
	var ids strings.Builder
	for _, e := range s.recent {
		ids.WriteString(e.ID)
	}
	return fmt.Sprintf("%d|%v|%s|%v|%s", s.unread, s.paused, s.until.Format(time.RFC3339), s.confirm, ids.String())
}

// status is the one line the tooltip shows.
func (s trayState) status(tr *i18n.Translator) string {
	switch {
	case s.confirm:
		return fmt.Sprintf(tr.T("Delete %d stored messages?"), s.unread)
	case s.paused:
		return fmt.Sprintf(tr.T("Paused until %s"), s.until.Local().Format("15:04"))
	case s.unread > 0:
		return fmt.Sprintf(tr.T("%d unread messages"), s.unread)
	default:
		return tr.T("No unread messages")
	}
}

// trayActions is what each entry does. They are passed in instead of captured so
// the menu can be built and read in a test.
type trayActions struct {
	clear     func()
	confirm   func()
	cancel    func()
	reconnect func()
	restart   func()
	open      func(history.Entry)
	quit      func()
	gate      *pause.Gate
	asService bool
}

// menu builds the entries.
//
// The confirmation lives in the menu instead of a dialog: a click that deletes a
// history deserves a second, explicit one, and that works on a desktop with no
// kdialog installed.
func menu(tr *i18n.Translator, s trayState, a trayActions) []tray.Item {
	if s.confirm {
		return []tray.Item{
			{ID: 1, Label: fmt.Sprintf(tr.T("Delete %d stored messages?"), s.unread), Enabled: false},
			{ID: 2, Separator: true},
			{ID: 30, Label: tr.T("Yes, delete them"), Enabled: true, OnClick: a.confirm},
			{ID: 31, Label: tr.T("Cancel"), Enabled: true, OnClick: a.cancel},
		}
	}

	items := []tray.Item{
		{ID: 1, Label: s.status(tr), Enabled: false},
		{ID: 2, Separator: true},
	}

	// The newest messages, by title. A menu can point at a message but it cannot
	// show its body: a body is what a window would be for.
	for i, e := range s.recent {
		entry := e
		items = append(items, tray.Item{ID: int32(100 + i), Label: entryLabel(entry), Enabled: true, OnClick: func() { a.open(entry) }})
	}
	if len(s.recent) > 0 {
		items = append(items, tray.Item{ID: 22, Separator: true})
	}

	if s.paused {
		items = append(items, tray.Item{ID: 13, Label: tr.T("Resume notifications"), Enabled: true, OnClick: a.gate.Resume})
	} else {
		for _, p := range []struct {
			id    int32
			label string
			d     time.Duration
		}{
			{10, tr.T("Pause for 30 minutes"), 30 * time.Minute},
			{11, tr.T("Pause for 1 hour"), time.Hour},
			{12, tr.T("Pause for 2 hours"), 2 * time.Hour},
		} {
			d := p.d
			items = append(items, tray.Item{ID: p.id, Label: p.label, Enabled: true, OnClick: func() { a.gate.Pause(d) }})
		}
	}

	if s.unread > 0 {
		items = append(items, tray.Item{ID: 20, Label: tr.T("Clear the history"), Enabled: true, OnClick: a.clear})
	}
	if a.asService {
		items = append(items, tray.Item{ID: 50, Label: tr.T("Restart the service"), Enabled: true, OnClick: a.restart})
	}
	items = append(items,
		tray.Item{ID: 40, Label: tr.T("Reconnect"), Enabled: true, OnClick: a.reconnect},
		tray.Item{ID: 21, Separator: true},
		tray.Item{ID: 3, Label: tr.T("Quit"), Enabled: true, OnClick: a.quit},
	)
	return items
}

// entryLabel is the line a message gets in the menu: its title, or the first
// line of its body when it has no title, cut so the menu stays a menu.
func entryLabel(e history.Entry) string {
	line := strings.TrimSpace(e.Title)
	if line == "" {
		line = strings.TrimSpace(strings.SplitN(e.Body, "\n", 2)[0])
	}
	if line == "" {
		line = e.ID
	}
	runes := []rune(line)
	if len(runes) > 42 {
		line = string(runes[:41]) + "…"
	}
	return line
}

// refreshTray keeps the icon saying how many messages are waiting and whether
// notifications are silenced, and rebuilds the menu when any of that changes.
func refreshTray(ctx context.Context, log *slog.Logger, tr *i18n.Translator, store counter, gate *pause.Gate, icon *tray.Icon, reconnect func(), asService bool, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	// The actions wake the loop so the menu answers the click at once instead of
	// waiting for the next tick.
	wake := make(chan struct{}, 1)
	nudge := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}

	confirm := false
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}

		until, paused := gate.Paused()
		state := trayState{unread: store.CountUnread(), paused: paused, until: until, confirm: confirm, recent: store.Recent(5)}
		if state.key() == last {
			continue
		}
		last = state.key()

		actions := trayActions{
			gate:      gate,
			asService: asService,
			clear:     func() { confirm = true; nudge() },
			cancel:    func() { confirm = false; nudge() },
			confirm: func() {
				removed, err := store.Clear()
				if err != nil {
					log.Error("clearing the history", "error", err)
				} else {
					log.Info("history cleared", "messages", removed)
				}
				confirm = false
				nudge()
			},
			reconnect: reconnect,
			restart: func() {
				// The order leaves in a separate unit because this process is about
				// to be stopped by the very restart it is asking for.
				go func() {
					if err := service.Restart(context.Background(), service.RunnerFunc); err != nil {
						log.Error("restarting the service", "error", err)
						return
					}
					log.Info("restart scheduled")
				}()
			},
			open: func(e history.Entry) {
				// Reading a message from the menu marks it up to there: the ones
				// before it came first, so they were seen too.
				if n, err := store.MarkReadUpTo(e.Topic, e.Time); err != nil {
					log.Warn("marking the messages as read", "error", err)
				} else {
					log.Info("marked as read from the menu", "messages", n, "up to", e.ID)
				}
				if e.Click != "" {
					openLink(log, e.Click)
				}
				nudge()
			},
			quit: icon.Quit,
		}

		icon.SetItems(menu(tr, state, actions))
		icon.SetTitle(state.status(tr))
	}
}

// openLink hands a link to the desktop. Without xdg-open the message is still
// marked as read: the click did what it could.
func openLink(log *slog.Logger, link string) {
	path, err := exec.LookPath("xdg-open")
	if err != nil {
		log.Info("no xdg-open in PATH: the link will not be opened", "link", link)
		return
	}
	cmd := exec.Command(path, link)
	if err := cmd.Start(); err != nil {
		log.Warn("opening the link", "link", link, "error", err)
		return
	}
	go func() { _ = cmd.Wait() }()
}

// ring is the sound of one message, or nothing.
//
// It answers whether to make a sound and with what, and it is built here so the
// delivery path does not have to know about priorities or configuration.
func ring(log *slog.Logger, cfg config.Config, alarm *sound.Player) func(context.Context, ntfy.Message) {
	return func(ctx context.Context, m ntfy.Message) {
		if !cfg.SoundEnabled(m.Priority) {
			log.Debug("no sound for this priority", "message", m.ID, "priority", m.Priority)
			return
		}
		played, err := alarm.Play(ctx)
		switch {
		case err != nil:
			// A desktop without a player is a fact of that desktop, not a reason
			// to drop the message.
			log.Warn("playing the sound", "message", m.ID, "error", err)
		case !played:
			log.Debug("the sound was skipped", "message", m.ID)
		}
	}
}
