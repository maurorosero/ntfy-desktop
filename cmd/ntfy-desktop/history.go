// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/maurorosero/ntfy-desktop/internal/history"
	"github.com/maurorosero/ntfy-desktop/internal/i18n"
)

const (
	// lineWidth is how much of the body a line shows before it is cut, so one
	// long message cannot flood the terminal.
	lineWidth = 80
	// historyTime is the layout of the date and time the listing prints, in the
	// clock of whoever runs it.
	historyTime = "2006-01-02 15:04"
)

// runHistory prints what arrived while nobody was looking: one line per stored
// message with the date, the topic, the title and the first line of the body.
func runHistory(opts options, tr *i18n.Translator, stdout, stderr io.Writer) int {
	dir, err := history.DefaultDir()
	if err != nil {
		newLogger(stderr, opts.level).Error("cannot locate the history", "error", err)
		return 1
	}

	store, err := history.Open(dir, history.DefaultLimit)
	if err != nil {
		newLogger(stderr, opts.level).Error("the history cannot be used", "path", dir, "error", err)
		return 1
	}
	// A file that is not a history is already out of the way; say so and go on
	// with what is left, because refusing to list anything would be worse.
	for _, warning := range store.Warnings() {
		newLogger(stderr, opts.level).Warn("a stored history was discarded", "error", warning)
	}

	if opts.skip {
		return skipToNow(opts, tr, store, stdout, stderr)
	}
	if opts.markRead != "" {
		return markReadTo(opts, tr, store, stdout, stderr)
	}

	entries := store.List(history.Filter{Unread: opts.unread})
	if len(entries) == 0 {
		if opts.unread {
			fmt.Fprintln(stdout, tr.T("no unread messages"))
			return 0
		}
		fmt.Fprintln(stdout, tr.T("the history is empty"))
		return 0
	}
	for _, e := range entries {
		fmt.Fprintln(stdout, entryLine(e, tr))
	}
	return 0
}

// entryLine renders one stored message. A star marks what has not been read;
// a space keeps the columns of the rest in place.
func entryLine(e history.Entry, tr *i18n.Translator) string {
	mark := " "
	if !e.Read {
		mark = "*"
	}

	title := strings.TrimSpace(e.Title)
	if title == "" {
		title = tr.T("(no title)")
	}

	line := fmt.Sprintf("%s %s  %s  %s", mark, e.Time.Local().Format(historyTime), e.Topic, title)
	if first := firstLine(e.Body); first != "" {
		line += " — " + first
	}
	return line
}

// firstLine is what the listing shows of the body: its first line, with the
// runs of spaces a sender left in it collapsed.
func firstLine(body string) string {
	body = strings.TrimSpace(body)
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = body[:i]
	}
	body = strings.Join(strings.Fields(body), " ")
	if r := []rune(body); len(r) > lineWidth {
		return string(r[:lineWidth]) + "…"
	}
	return body
}

// skipToNow discards what is stored and forgets how far it was read, so the
// next subscription starts live.
//
// It is the answer to a backlog that was already read somewhere else: nothing
// is shown, nothing is asked, and the same messages do not come back on the
// next start. The daemon holds its resume point in memory, so the change takes
// effect when the service restarts, and the output says so.
func skipToNow(opts options, tr *i18n.Translator, store *history.Store, stdout, stderr io.Writer) int {
	log := newLogger(stderr, opts.level)

	topics := store.Topics()
	if len(topics) == 0 {
		fmt.Fprintln(stdout, tr.T("there is nothing stored to discard"))
		return 0
	}

	cursors := openState(log)
	discarded := 0
	for _, topic := range topics {
		removed, err := store.Purge(topic)
		if err != nil {
			log.Error("discarding the stored messages", "topic", topic, "error", err)
			return 1
		}
		discarded += removed
		if cursors == nil {
			continue
		}
		if err := cursors.Forget(topic); err != nil {
			log.Warn("forgetting the read cursor", "topic", topic, "error", err)
		}
	}

	fmt.Fprintln(stdout, tr.T("discarded %d messages from %d topics", discarded, len(topics)))
	fmt.Fprintln(stdout, tr.T("restart the service so it resumes from now: systemctl --user restart ntfy-desktop"))
	return 0
}

// markReadTo marks every message up to the given one as read and moves the
// cursor there.
//
// "Up to here" is the honest reading of a person pointing at a message: the ones
// before it came first, so they were seen. What arrived after stays unread,
// which is what the counter of the tray shows.
func markReadTo(opts options, tr *i18n.Translator, store *history.Store, stdout, stderr io.Writer) int {
	log := newLogger(stderr, opts.level)

	entry, ok := store.Find(opts.markRead)
	if !ok {
		fmt.Fprintln(stderr, tr.T("there is no message with that id"))
		return 1
	}

	changed, err := store.MarkReadUpTo(entry.Topic, entry.Time)
	if err != nil {
		log.Error("marking the messages as read", "error", err)
		return 1
	}

	if cursors := openState(log); cursors != nil {
		if err := cursors.Set(entry.Topic, entry.ID, entry.Time); err != nil {
			log.Warn("moving the read cursor", "error", err)
		}
	}

	fmt.Fprintln(stdout, tr.T("marked %d messages as read up to %s", changed, entry.ID))
	return 0
}
