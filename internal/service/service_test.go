// SPDX-License-Identifier: GPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// recorder collects the orders a runner received.
type recorder struct {
	orders []string
	output string
	err    error
}

func (r *recorder) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.orders = append(r.orders, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	return []byte(r.output), r.err
}

func TestActiveReadsTheServiceState(t *testing.T) {
	cases := []struct {
		name   string
		output string
		err    error
		want   bool
	}{
		{"the service is running", "active\n", nil, true},
		{"the service is stopped", "inactive\n", nil, false},
		{"the service does not exist", "", errors.New("exit status 4"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &recorder{output: c.output, err: c.err}
			if got := Active(context.Background(), r.run); got != c.want {
				t.Errorf("Active() = %v; want %v", got, c.want)
			}
		})
	}
}

// TestRestartGoesThroughATransientUnit is the whole point: the order must not
// run inside the cgroup that is about to be stopped.
func TestRestartGoesThroughATransientUnit(t *testing.T) {
	r := &recorder{}
	if err := Restart(context.Background(), r.run); err != nil {
		t.Fatalf("Restart() = %v; want no error", err)
	}
	if len(r.orders) != 1 {
		t.Fatalf("orders = %v; want one", r.orders)
	}
	order := r.orders[0]
	for _, want := range []string{"systemd-run --user", "--on-active=", "systemctl --user restart " + Unit} {
		if !strings.Contains(order, want) {
			t.Errorf("order = %q; want it to contain %q", order, want)
		}
	}
}

func TestRestartReportsWhatSystemdSaid(t *testing.T) {
	r := &recorder{output: "Failed to connect to bus", err: errors.New("exit status 1")}
	err := Restart(context.Background(), r.run)
	if err == nil {
		t.Fatal("Restart() = no error; want the failure reported")
	}
	if !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Errorf("error = %v; want it to carry what systemd said", err)
	}
}
