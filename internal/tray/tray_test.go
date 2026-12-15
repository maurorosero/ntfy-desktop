// SPDX-License-Identifier: GPL-3.0-or-later

package tray

import (
	"bufio"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// sessionBus starts a private bus for one test.
//
// A test that needs the real session bus of whoever runs it is a test that only
// passes on a desktop; this one runs anywhere dbus-daemon is installed, which is
// where the client runs anyway.
func sessionBus(t *testing.T) *dbus.Conn {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}

	cmd := exec.Command(bin, "--session", "--fork", "--print-address=1", "--print-pid=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("reading the bus address: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting dbus-daemon: %v", err)
	}

	scanner := bufio.NewScanner(out)
	if !scanner.Scan() {
		t.Fatalf("dbus-daemon printed no address")
	}
	address := strings.TrimSpace(scanner.Text())
	if !scanner.Scan() {
		t.Fatalf("dbus-daemon printed no pid")
	}
	pid := strings.TrimSpace(scanner.Text())

	t.Cleanup(func() {
		if p, err := exec.LookPath("kill"); err == nil {
			_ = exec.Command(p, pid).Run()
		}
	})

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatalf("connecting to the private bus: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// fakeWatcher is the desktop side: it records what asks to be shown.
type fakeWatcher struct {
	mu   sync.Mutex
	seen []string
}

func (f *fakeWatcher) RegisterStatusNotifierItem(name string) *dbus.Error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, name)
	return nil
}

func (f *fakeWatcher) registered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func installWatcher(t *testing.T, conn *dbus.Conn) *fakeWatcher {
	t.Helper()
	w := &fakeWatcher{}
	if err := conn.Export(w, watcherPath, watcherName); err != nil {
		t.Fatalf("exporting the watcher: %v", err)
	}
	reply, err := conn.RequestName(watcherName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("taking the watcher name: %v (reply %v)", err, reply)
	}
	return w
}

func TestRegisterAsksTheDesktopToShowIt(t *testing.T) {
	conn := sessionBus(t)
	watcher := installWatcher(t, conn)

	icon, err := New(conn, "ntfy-desktop", []Item{{ID: 1, Label: "Limpiar", Enabled: true}})
	if err != nil {
		t.Fatalf("New() = %v; want no error", err)
	}
	if err := icon.Register(); err != nil {
		t.Fatalf("Register() = %v; want no error", err)
	}
	defer icon.Close()

	seen := watcher.registered()
	if len(seen) != 1 || seen[0] != icon.BusName() {
		t.Errorf("registered = %v; want [%s]", seen, icon.BusName())
	}
}

func TestRegisterWithoutADesktopSaysSo(t *testing.T) {
	conn := sessionBus(t)

	icon, err := New(conn, "ntfy-desktop", nil)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	err = icon.Register()
	if err == nil {
		t.Fatal("Register() without a watcher = no error; want ErrNoWatcher")
	}
	if !isNoWatcher(err) {
		t.Errorf("Register() = %v; want it to wrap ErrNoWatcher", err)
	}
}

func isNoWatcher(err error) bool {
	for err != nil {
		if err == ErrNoWatcher {
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

func TestMenuCarriesTheEntries(t *testing.T) {
	conn := sessionBus(t)
	installWatcher(t, conn)

	items := []Item{
		{ID: 1, Label: "Conectado", Enabled: false},
		{ID: 2, Separator: true},
		{ID: 3, Label: "Limpiar el historial", Enabled: true},
	}
	icon, err := New(conn, "ntfy-desktop", items)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := icon.Register(); err != nil {
		t.Fatalf("Register() = %v", err)
	}
	defer icon.Close()

	var revision uint32
	var root layout
	call := conn.Object(icon.BusName(), menuPath).Call(menuInterface+".GetLayout", 0, int32(0), int32(-1), []string{})
	if call.Err != nil {
		t.Fatalf("GetLayout() = %v", call.Err)
	}
	if err := call.Store(&revision, &root); err != nil {
		t.Fatalf("reading the layout: %v", err)
	}
	if len(root.Children) != 3 {
		t.Fatalf("the menu has %d entries; want 3", len(root.Children))
	}

	var first layout
	if err := root.Children[0].Store(&first); err != nil {
		t.Fatalf("reading the first entry: %v", err)
	}
	if got := first.Props["label"].Value(); got != "Conectado" {
		t.Errorf("the first entry reads %q; want Conectado", got)
	}
	if got := first.Props["enabled"].Value(); got != false {
		t.Errorf("the first entry is enabled; want it greyed out")
	}
}

func TestChoosingAnEntryRunsItsAction(t *testing.T) {
	conn := sessionBus(t)
	installWatcher(t, conn)

	done := make(chan struct{}, 1)
	icon, err := New(conn, "ntfy-desktop", []Item{
		{ID: 7, Label: "Limpiar", Enabled: true, OnClick: func() { done <- struct{}{} }},
	})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := icon.Register(); err != nil {
		t.Fatalf("Register() = %v", err)
	}
	defer icon.Close()

	obj := conn.Object(icon.BusName(), menuPath)
	if call := obj.Call(menuInterface+".Event", 0, int32(7), "clicked", dbus.MakeVariant(""), uint32(0)); call.Err != nil {
		t.Fatalf("Event() = %v", call.Err)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the action of the chosen entry did not run")
	}
}

func TestAGreyedOutEntryDoesNothing(t *testing.T) {
	conn := sessionBus(t)
	installWatcher(t, conn)

	ran := make(chan struct{}, 1)
	icon, err := New(conn, "ntfy-desktop", []Item{
		{ID: 9, Label: "Sin conexión", Enabled: false, OnClick: func() { ran <- struct{}{} }},
	})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := icon.Register(); err != nil {
		t.Fatalf("Register() = %v", err)
	}
	defer icon.Close()

	obj := conn.Object(icon.BusName(), menuPath)
	if call := obj.Call(menuInterface+".Event", 0, int32(9), "clicked", dbus.MakeVariant(""), uint32(0)); call.Err != nil {
		t.Fatalf("Event() = %v", call.Err)
	}

	select {
	case <-ran:
		t.Error("a greyed out entry ran its action")
	case <-time.After(300 * time.Millisecond):
	}
}

// TestSetItemsRewritesTheMenu is what makes the count visible: the host keeps the
// menu it read, so the new entries have to be published.
func TestSetItemsRewritesTheMenu(t *testing.T) {
	conn := sessionBus(t)
	installWatcher(t, conn)

	icon, err := New(conn, "ntfy-desktop", []Item{{ID: 1, Label: "No unread messages", Enabled: false}})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := icon.Register(); err != nil {
		t.Fatalf("Register() = %v", err)
	}
	defer icon.Close()

	icon.SetItems([]Item{{ID: 1, Label: "3 unread messages", Enabled: false}})

	var revision uint32
	var root layout
	call := conn.Object(icon.BusName(), menuPath).Call(menuInterface+".GetLayout", 0, int32(0), int32(-1), []string{})
	if call.Err != nil {
		t.Fatalf("GetLayout() = %v", call.Err)
	}
	if err := call.Store(&revision, &root); err != nil {
		t.Fatalf("reading the layout: %v", err)
	}
	var first layout
	if err := root.Children[0].Store(&first); err != nil {
		t.Fatalf("reading the first entry: %v", err)
	}
	if got, want := first.Props["label"].Value(), "3 unread messages"; got != want {
		t.Errorf("the entry reads %q; want %q", got, want)
	}
}
