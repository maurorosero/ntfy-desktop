// SPDX-License-Identifier: GPL-3.0-or-later

// Package service restarts the client when it runs as a user service.
//
// Restarting from inside the service is not an ordinary command: systemd stops
// the whole cgroup, which includes the child that asked for the restart. The only
// way it works is to hand the order to a transient unit outside this one, so the
// order outlives the process that gave it.
package service

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Unit is the user unit the package installs.
const Unit = "ntfy-desktop.service"

// Runner runs a command and returns its combined output. It exists so the tests
// can read the order without running systemd.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// RunnerFunc is the real runner: the one that talks to systemd.
func RunnerFunc(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// Active reports whether the client is running as a user service right now.
//
// A client started from a terminal answers false, and the menu then offers no
// restart: there would be no service to restart.
func Active(ctx context.Context, run Runner) bool {
	out, err := run(ctx, "systemctl", "--user", "is-active", Unit)
	return err == nil && strings.TrimSpace(string(out)) == "active"
}

// Restart asks systemd to restart the unit after a moment, through a transient
// unit that lives outside this cgroup.
//
// The delay is not politeness: the order has to leave before the current process
// dies, and one second is enough for the bus call and the reply.
func Restart(ctx context.Context, run Runner) error {
	if _, err := exec.LookPath("systemd-run"); err != nil {
		// Without a transient unit the restart would kill its own author, so it is
		// better to say so than to leave a half restart behind.
		return fmt.Errorf("systemd-run is not available: %w", err)
	}
	delay := fmt.Sprintf("--on-active=%dms", (700 * time.Millisecond).Milliseconds())
	out, err := run(ctx, "systemd-run", "--user", "--collect", "--quiet", delay,
		"systemctl", "--user", "restart", Unit)
	if err != nil {
		return fmt.Errorf("scheduling the restart: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
