// SPDX-License-Identifier: GPL-3.0-or-later

package tray

import (
	"fmt"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// layout is one node of the menu, as the specification describes it:
// (id, properties, children).
type layout struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

// property is one (id, name, value) triple, the shape the group calls answer.
type property struct {
	ID    int32
	Name  string
	Value dbus.Variant
}

// dbusmenuEvent is one entry of an EventGroup call.
type dbusmenuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

// menu is the object that answers com.canonical.dbusmenu.
//
// The methods live on their own type because that is how they get exported as
// one interface: exporting them one by one leaves the host answering "the object
// does not implement the interface" when it asks for the menu.
type menu struct {
	icon *Icon
}

// exportMenu publishes the menu and its properties.
func (t *Icon) exportMenu(items []Item) error {
	t.items = append([]Item(nil), items...)

	_, err := prop.Export(t.conn, menuPath, prop.Map{
		menuInterface: {
			"Version":       &prop.Prop{Value: uint32(3), Writable: false, Emit: prop.EmitFalse},
			"TextDirection": &prop.Prop{Value: "ltr", Writable: false, Emit: prop.EmitFalse},
			"Status":        &prop.Prop{Value: "normal", Writable: false, Emit: prop.EmitFalse},
			"IconThemePath": &prop.Prop{Value: []string{}, Writable: false, Emit: prop.EmitFalse},
		},
	})
	if err != nil {
		return fmt.Errorf("exporting the menu properties: %w", err)
	}

	if err := t.conn.Export(menu{icon: t}, menuPath, menuInterface); err != nil {
		return fmt.Errorf("exporting the menu: %w", err)
	}
	return nil
}

// GetLayout is what the host calls to draw the menu.
func (m menu) GetLayout(parentID int32, depth int32, names []string) (uint32, layout, *dbus.Error) {
	return 1, m.icon.root(), nil
}

// root builds the menu: the item at id 0 and its entries as children.
func (t *Icon) root() layout {
	t.mu.Lock()
	defer t.mu.Unlock()

	children := make([]dbus.Variant, 0, len(t.items))
	for _, item := range t.items {
		node := layout{ID: item.ID, Props: map[string]dbus.Variant{}}
		if item.Separator {
			node.Props["type"] = dbus.MakeVariant("separator")
			children = append(children, dbus.MakeVariant(node))
			continue
		}
		node.Props["label"] = dbus.MakeVariant(item.Label)
		node.Props["enabled"] = dbus.MakeVariant(item.Enabled)
		node.Props["visible"] = dbus.MakeVariant(true)
		children = append(children, dbus.MakeVariant(node))
	}
	return layout{ID: 0, Props: map[string]dbus.Variant{}, Children: children}
}

// GetGroupProperties answers the flat form of the same information, which some
// hosts ask for instead of the layout.
func (m menu) GetGroupProperties(ids []int32, names []string) ([]property, *dbus.Error) {
	return m.icon.properties(), nil
}

// GetProperty answers one property of one entry.
func (m menu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	for _, p := range m.icon.properties() {
		if p.ID == id && p.Name == name {
			return p.Value, nil
		}
	}
	return dbus.MakeVariant(""), nil
}

// properties is every entry as (id, name, value).
func (t *Icon) properties() []property {
	t.mu.Lock()
	defer t.mu.Unlock()

	var out []property
	for _, item := range t.items {
		if item.Separator {
			out = append(out, property{ID: item.ID, Name: "type", Value: dbus.MakeVariant("separator")})
			continue
		}
		out = append(out,
			property{ID: item.ID, Name: "label", Value: dbus.MakeVariant(item.Label)},
			property{ID: item.ID, Name: "enabled", Value: dbus.MakeVariant(item.Enabled)},
			property{ID: item.ID, Name: "visible", Value: dbus.MakeVariant(true)},
		)
	}
	return out
}

// Event is what the host calls when something happens to an entry.
func (m menu) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	// "clicked" is the only event that means the person chose the entry; the
	// others (hovered, opened, closed) are noise for a menu of actions.
	if eventID != "clicked" {
		return nil
	}
	m.icon.run(id)
	return nil
}

// EventGroup is Event for several entries at once.
func (m menu) EventGroup(events []dbusmenuEvent) ([]int32, *dbus.Error) {
	var failed []int32
	for _, e := range events {
		if err := m.Event(e.ID, e.EventID, e.Data, e.Timestamp); err != nil {
			failed = append(failed, e.ID)
		}
	}
	return failed, nil
}

// run calls the action of an entry, outside the lock: an action may take a
// moment and must not block the bus.
func (t *Icon) run(id int32) {
	t.mu.Lock()
	var action func()
	for _, item := range t.items {
		if item.ID == id && item.Enabled && item.OnClick != nil {
			action = item.OnClick
			break
		}
	}
	t.mu.Unlock()

	if action != nil {
		action()
	}
}

// AboutToShow is the host asking whether the menu changed before opening it.
func (m menu) AboutToShow(id int32) (bool, *dbus.Error) { return false, nil }

// AboutToShowGroup is the same question for several entries.
func (m menu) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	return nil, nil, nil
}

// SetItems replaces the menu and tells the host to draw it again.
//
// Without the signal the host keeps the copy it read when it opened the menu,
// which is how a counter ends up showing yesterday's number.
func (t *Icon) SetItems(items []Item) {
	t.mu.Lock()
	t.items = append([]Item(nil), items...)
	t.revision++
	revision := t.revision
	t.mu.Unlock()

	if t.conn == nil {
		return
	}
	_ = t.conn.Emit(menuPath, menuInterface+".LayoutUpdated", revision, int32(0))
}
