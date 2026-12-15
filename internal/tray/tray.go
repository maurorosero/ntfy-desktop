// SPDX-License-Identifier: GPL-3.0-or-later

// Package tray puts the client in the desktop's notification area.
//
// It speaks StatusNotifierItem over the session bus, which is what KDE, XFCE,
// Cinnamon and every desktop with an AppIndicator host understand. It needs no
// cgo, no GTK and no Qt: the icon and the menu are D-Bus objects and the desktop
// draws them.
package tray

import (
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

const (
	// busNamePrefix is the name the item takes on the bus. The specification
	// asks for one per item, and the pid keeps two instances apart.
	busNamePrefix = "org.kde.StatusNotifierItem"
	// itemPath is where the item lives. One item, one path.
	itemPath = dbus.ObjectPath("/StatusNotifierItem")
	// menuPath is where its menu lives.
	menuPath = dbus.ObjectPath("/MenuBar")

	sniInterface  = "org.kde.StatusNotifierItem"
	menuInterface = "com.canonical.dbusmenu"
	watcherName   = "org.kde.StatusNotifierWatcher"
	watcherPath   = dbus.ObjectPath("/StatusNotifierWatcher")

	// statusActive is the only status this client uses: it has no passive mode
	// of its own, and a paused client is still running.
	statusActive = "Active"
	// category says where the host should put it, not what it does.
	category = "ApplicationStatus"
	// iconName is a name from the icon theme. Without a themed icon the host
	// shows an empty square, so the packaging ships this name.
	iconName = "ntfy-desktop"
)

// ErrNoWatcher reports that the desktop has nowhere to show an icon: it is not
// a failure of the client, it is a session without a notification area.
var ErrNoWatcher = errors.New("the desktop has no notification area")

// Item is one entry of the menu.
type Item struct {
	// ID is the identifier the host sends back when the entry is chosen. Zero
	// and negative numbers are reserved by the specification.
	ID int32
	// Label is what the person reads.
	Label string
	// Enabled false shows the entry greyed out, which is how a state that
	// cannot be acted on is reported.
	Enabled bool
	// Separator draws a line instead of an entry: Label is then ignored.
	Separator bool
	// OnClick runs when the entry is chosen. It runs on the bus goroutine, so
	// it has to return quickly.
	OnClick func()
}

// Icon is the item and its menu.
type Icon struct {
	mu   sync.Mutex
	conn *dbus.Conn
	name string

	items    []Item
	revision uint32
	quit     func()

	props  *prop.Properties
	title  *prop.Prop
	status *prop.Prop
	icon   *prop.Prop
}

// New prepares an icon on conn with a title and a menu.
//
// It does not touch the bus beyond taking its name: Register is the step that
// makes it visible, so a caller can build the menu and correct it before anyone
// sees it.
func New(conn *dbus.Conn, title string, items []Item) (*Icon, error) {
	if conn == nil {
		return nil, fmt.Errorf("no session bus")
	}
	return &Icon{
		conn:   conn,
		name:   fmt.Sprintf("%s-%d-1", busNamePrefix, os.Getpid()),
		items:  append([]Item(nil), items...),
		title:  &prop.Prop{Value: title, Writable: false, Emit: prop.EmitTrue},
		status: &prop.Prop{Value: statusActive, Writable: false, Emit: prop.EmitTrue},
		// The name is the whole story: the package installs ntfy-desktop into the
		// hicolor theme, so every host that reads IconName finds it. Publishing a
		// pixmap as well was measured and made no difference in Plasma.
		icon: &prop.Prop{Value: iconName, Writable: false, Emit: prop.EmitTrue},
	}, nil
}

// BusName is the name the item takes, exposed for tests and for the log.
func (t *Icon) BusName() string { return t.name }

// Register exports the item and asks the desktop to show it.
//
// A desktop without a watcher yields ErrNoWatcher, which the caller reports and
// keeps working: the client is useful without an icon.
func (t *Icon) Register() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	reply, err := t.conn.RequestName(t.name, dbus.NameFlagDoNotQueue)
	if err != nil {
		return fmt.Errorf("taking the bus name %s: %w", t.name, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("the bus name %s is already taken", t.name)
	}

	const noEmit = prop.EmitFalse
	props, err := prop.Export(t.conn, itemPath, prop.Map{
		sniInterface: {
			"Category":      &prop.Prop{Value: category, Writable: false, Emit: noEmit},
			"Id":            &prop.Prop{Value: "ntfy-desktop", Writable: false, Emit: noEmit},
			"Title":         t.title,
			"Status":        t.status,
			"IconName":      t.icon,
			"Menu":          &prop.Prop{Value: menuPath, Writable: false, Emit: noEmit},
			"ItemIsMenu":    &prop.Prop{Value: false, Writable: false, Emit: noEmit},
			"WindowId":      &prop.Prop{Value: int32(0), Writable: false, Emit: noEmit},
			"IconThemePath": &prop.Prop{Value: "", Writable: false, Emit: noEmit},
		},
	})
	if err != nil {
		t.conn.ReleaseName(t.name)
		return fmt.Errorf("exporting the item properties: %w", err)
	}
	t.props = props

	// The methods the specification requires. None opens a window: the client
	// has no window to open, so they only acknowledge the click.
	type method struct {
		name string
		fn   any
	}
	for _, m := range []method{
		{"Activate", func(x, y int32) *dbus.Error { return nil }},
		{"SecondaryActivate", func(x, y int32) *dbus.Error { return nil }},
		{"ContextMenu", func(x, y int32) *dbus.Error { return nil }},
		{"Scroll", func(delta int32, orientation string) *dbus.Error { return nil }},
	} {
		if err := t.conn.Export(m.fn, itemPath, sniInterface+"."+m.name); err != nil {
			t.conn.ReleaseName(t.name)
			return fmt.Errorf("exporting %s: %w", m.name, err)
		}
	}

	if err := t.exportMenu(t.items); err != nil {
		t.conn.ReleaseName(t.name)
		return err
	}

	watcher := t.conn.Object(watcherName, watcherPath)
	call := watcher.Call("org.kde.StatusNotifierWatcher.RegisterStatusNotifierItem", 0, t.name)
	if call.Err != nil {
		return fmt.Errorf("%w: %v", ErrNoWatcher, call.Err)
	}
	return nil
}

// Close takes the item off the bus.
func (t *Icon) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn == nil {
		return
	}
	_, _ = t.conn.ReleaseName(t.name)
	t.conn = nil
}

// SetTitle changes the text the desktop shows in the tooltip.
func (t *Icon) SetTitle(title string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.title.Value = title
	if t.props != nil {
		t.props.SetMust(sniInterface, "Title", title)
	}
}

// SetIcon changes the themed icon, which is how a state is shown without adding
// a menu entry for it.
func (t *Icon) SetIcon(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.icon.Value = name
	if t.props != nil {
		t.props.SetMust(sniInterface, "IconName", name)
	}
}

// SetQuit remembers how to stop the client, so a menu rebuilt later can offer it
// again without the caller having to keep the closure around.
func (t *Icon) SetQuit(fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.quit = fn
}

// Quit runs what SetQuit remembered.
func (t *Icon) Quit() {
	t.mu.Lock()
	fn := t.quit
	t.mu.Unlock()
	if fn != nil {
		fn()
	}
}
