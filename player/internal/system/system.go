// Package system wraps the few host operations the Admin UI is allowed to
// perform: restarting the player service and rebooting the device (P-006).
//
// These are separated behind an interface for two reasons. They are the only
// genuinely destructive actions the player can take, so they need one
// auditable place to live; and on a developer workstation there is no
// systemd unit to restart and rebooting would be actively hostile, so the
// workstation build gets an implementation that refuses instead.
package system

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
)

// ErrNotPermitted means the operation is disabled by configuration or is not
// available on this host.
var ErrNotPermitted = errors.New("operation is not permitted on this host")

// Controller performs privileged host operations.
type Controller interface {
	// RestartService restarts the player service. On success the process is
	// about to be terminated by systemd, so callers should respond to the
	// operator before this takes effect.
	RestartService(ctx context.Context) error
	// Reboot restarts the device.
	Reboot(ctx context.Context) error
	// Capabilities reports which operations will actually work, so the UI can
	// hide controls that cannot succeed.
	Capabilities() Capabilities
}

// Capabilities describes what the host allows.
type Capabilities struct {
	CanRestartService bool
	CanReboot         bool
	// Reason explains any disabled capability.
	Reason string
}

// New returns the Controller appropriate for cfg: a systemd-backed one when
// systemctl is present, and a refusing one otherwise.
func New(cfg config.SystemConfig, log *slog.Logger) Controller {
	if log == nil {
		log = slog.Default()
	}
	if cfg.SystemctlPath == "" {
		return Unavailable{Reason: "systemctl is not configured"}
	}
	if _, err := os.Stat(cfg.SystemctlPath); err != nil {
		if resolved, lookErr := exec.LookPath("systemctl"); lookErr == nil {
			cfg.SystemctlPath = resolved
		} else {
			return Unavailable{Reason: "systemctl is not available on this host"}
		}
	}
	return &Systemd{cfg: cfg, log: log.With("component", "system")}
}

// Systemd drives the host through systemctl.
//
// The player runs as an unprivileged service account, so these commands rely
// on the narrow sudoers rule installed by provisioning
// (see provisioning/files/sudoers-phs-player). Nothing else is granted.
type Systemd struct {
	cfg config.SystemConfig
	log *slog.Logger
}

// Capabilities implements Controller.
func (s *Systemd) Capabilities() Capabilities {
	caps := Capabilities{CanRestartService: true, CanReboot: s.cfg.AllowReboot}
	if !s.cfg.AllowReboot {
		caps.Reason = "reboot is disabled in the player configuration"
	}
	return caps
}

// RestartService implements Controller.
func (s *Systemd) RestartService(ctx context.Context) error {
	s.log.Warn("restarting player service on operator request", "unit", s.cfg.ServiceName)
	// systemctl restart of our own unit kills this process, so the command
	// never returns normally. Run it detached and let systemd take over.
	return s.run(ctx, "restart", s.cfg.ServiceName)
}

// Reboot implements Controller.
func (s *Systemd) Reboot(ctx context.Context) error {
	if !s.cfg.AllowReboot {
		return fmt.Errorf("%w: reboot is disabled in the player configuration", ErrNotPermitted)
	}
	s.log.Warn("rebooting device on operator request")
	return s.run(ctx, "reboot")
}

func (s *Systemd) run(ctx context.Context, args ...string) error {
	// A short deadline: if systemctl has not acted in a few seconds
	// something is wrong, and the operator deserves an error rather than a
	// hung page.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	argv := append([]string{s.cfg.SystemctlPath}, args...)
	if os.Geteuid() != 0 {
		argv = append([]string{"sudo", "-n"}, argv...)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w (%s)", argv[0], err, string(out))
	}
	return nil
}

// Unavailable refuses every privileged operation. It is what a developer
// workstation gets.
type Unavailable struct {
	Reason string
}

// Capabilities implements Controller.
func (u Unavailable) Capabilities() Capabilities {
	return Capabilities{Reason: u.Reason}
}

// RestartService implements Controller.
func (u Unavailable) RestartService(context.Context) error {
	return fmt.Errorf("%w: %s", ErrNotPermitted, u.Reason)
}

// Reboot implements Controller.
func (u Unavailable) Reboot(context.Context) error {
	return fmt.Errorf("%w: %s", ErrNotPermitted, u.Reason)
}
