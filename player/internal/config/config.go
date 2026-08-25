// Package config loads and validates the player's on-disk configuration.
//
// Configuration is a single JSON document (default
// /etc/phs-player/config.json) that is written by provisioning and edited
// rarely. Anything that changes during normal operation — the active program,
// the media library — lives in the state database instead, not here.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Config is the complete player configuration.
type Config struct {
	// PlayerID is the stable machine identity assigned at provisioning time.
	PlayerID string `json:"player_id"`
	// PlayerName is the human label shown in the UIs ("Front Gallery").
	PlayerName string `json:"player_name"`

	// DataDir holds media, staging, active and state subdirectories.
	DataDir string `json:"data_dir"`
	// RuntimeDir holds ephemeral files such as the mpv IPC socket.
	RuntimeDir string `json:"runtime_dir"`

	HTTP     HTTPConfig     `json:"http"`
	Playback PlaybackConfig `json:"playback"`
	// Controller is inert until a URL is set; the player is fully functional
	// without it.
	Controller ControllerConfig `json:"controller"`
	System     SystemConfig     `json:"system"`
}

// HTTPConfig configures the local web interfaces and API.
type HTTPConfig struct {
	// Listen is the address for the combined Simple Mode + Admin server.
	Listen string `json:"listen"`
	// AdminUser and AdminPasswordHash gate the /admin tree and every
	// destructive API route (SPEC §9). AdminPasswordHash is a PBKDF2 hash
	// produced by `phs-player hash-password`; a plaintext password is never
	// stored.
	AdminUser         string `json:"admin_user"`
	AdminPasswordHash string `json:"admin_password_hash"`
	// AllowUnauthenticatedAdmin permits admin access with no credential
	// configured. Intended for workstation development only; the player logs
	// a warning at startup whenever it is enabled.
	AllowUnauthenticatedAdmin bool `json:"allow_unauthenticated_admin"`
	// MaxUploadBytes caps a single media upload. Zero means the default.
	MaxUploadBytes int64 `json:"max_upload_bytes"`
}

// PlaybackConfig selects and configures the playback engine.
type PlaybackConfig struct {
	// Engine is "mpv", "null" or "auto". "null" simulates playback with a
	// timer, which is what makes the player runnable on a developer
	// workstation; "auto" uses mpv when it is installed and falls back to
	// the simulated engine when it is not. Production configuration should
	// say "mpv" explicitly so that a missing mpv is a loud failure rather
	// than a silently blank display.
	Engine string `json:"engine"`
	// MPVPath is the mpv executable (looked up on PATH when relative).
	MPVPath string `json:"mpv_path"`
	// MPVArgs are appended to the arguments the player computes itself. On a
	// Pi running without a desktop this is typically
	// ["--vo=gpu", "--gpu-context=drm", "--profile=fast",
	// "--video-sync=display-resample"]: the first two get a picture onto a
	// screen with no X server, and the last two keep presentation on the
	// display clock, without which SD sources judder audibly out of sync.
	MPVArgs []string `json:"mpv_args"`
	// AutoStart resumes the active program as soon as the service starts
	// (P-001). Disable only for debugging.
	AutoStart bool `json:"auto_start"`
	// DefaultImageDurationSeconds applies to image items with no explicit
	// duration.
	DefaultImageDurationSeconds int `json:"default_image_duration_seconds"`
	// RestartBackoffSeconds is the initial delay before restarting a dead
	// engine; it backs off exponentially up to a minute.
	RestartBackoffSeconds int `json:"restart_backoff_seconds"`
}

// ControllerConfig configures optional reconciliation with a central
// controller. Reserved for M4; the player ignores it while URL is empty.
type ControllerConfig struct {
	URL                 string `json:"url"`
	Token               string `json:"token"`
	PollIntervalSeconds int    `json:"poll_interval_seconds"`
}

// Enabled reports whether a controller has been configured.
func (c ControllerConfig) Enabled() bool { return strings.TrimSpace(c.URL) != "" }

// SystemConfig describes how the player is allowed to touch the host.
type SystemConfig struct {
	// ServiceName is the systemd unit to restart on operator request.
	ServiceName string `json:"service_name"`
	// AllowReboot enables the Admin UI reboot control.
	AllowReboot bool `json:"allow_reboot"`
	// SystemctlPath and RebootCommand allow overriding the host commands;
	// empty values disable the corresponding control.
	SystemctlPath string `json:"systemctl_path"`
	// DRMDir is where HDMI connector status is read from. Overridable for
	// tests and non-Pi hosts.
	DRMDir string `json:"drm_dir"`
	// ThermalFile is the sysfs file holding CPU temperature in millidegrees.
	ThermalFile string `json:"thermal_file"`
}

// DefaultPath is where the player looks for its configuration when no
// -config flag is given.
const DefaultPath = "/etc/phs-player/config.json"

// Default returns a configuration with production-sensible values and no
// identity. Callers must still set PlayerID.
func Default() Config {
	return Config{
		DataDir:    "/var/lib/phs-player",
		RuntimeDir: "/run/phs-player",
		HTTP: HTTPConfig{
			Listen:         ":8080",
			AdminUser:      "admin",
			MaxUploadBytes: 8 << 30, // 8 GiB
		},
		Playback: PlaybackConfig{
			Engine:                      "mpv",
			MPVPath:                     "mpv",
			AutoStart:                   true,
			DefaultImageDurationSeconds: 10,
			RestartBackoffSeconds:       2,
		},
		Controller: ControllerConfig{PollIntervalSeconds: 30},
		System: SystemConfig{
			ServiceName:   "phs-player",
			AllowReboot:   true,
			SystemctlPath: "/usr/bin/systemctl",
			DRMDir:        "/sys/class/drm",
			ThermalFile:   "/sys/class/thermal/thermal_zone0/temp",
		},
	}
}

// Engine names understood by PlaybackConfig.Engine.
const (
	EngineMPV  = "mpv"
	EngineNull = "null"
	EngineAuto = "auto"
)

// Load reads configuration from path, layering it over Default(). A missing
// file is not an error when optional is true, which lets the player come up
// on a workstation with nothing installed.
func Load(path string, optional bool) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && optional:
		return cfg, nil
	case err != nil:
		return cfg, fmt.Errorf("read config %s: %w", path, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// Validate normalises and checks the configuration, returning the cleaned
// copy. It is called after any flag overrides have been applied.
func (c Config) Validate() (Config, error) {
	c.PlayerID = strings.TrimSpace(c.PlayerID)
	c.PlayerName = strings.TrimSpace(c.PlayerName)
	if c.PlayerID == "" {
		return c, errors.New("player_id must be set (provisioning assigns it with --name)")
	}
	if c.PlayerName == "" {
		c.PlayerName = c.PlayerID
	}
	if c.DataDir == "" {
		return c, errors.New("data_dir must be set")
	}
	abs, err := filepath.Abs(c.DataDir)
	if err != nil {
		return c, fmt.Errorf("data_dir: %w", err)
	}
	c.DataDir = abs
	if c.RuntimeDir == "" {
		c.RuntimeDir = filepath.Join(c.DataDir, "run")
	}
	if abs, err = filepath.Abs(c.RuntimeDir); err != nil {
		return c, fmt.Errorf("runtime_dir: %w", err)
	}
	c.RuntimeDir = abs

	if c.HTTP.Listen == "" {
		c.HTTP.Listen = ":8080"
	}
	if c.HTTP.AdminUser == "" {
		c.HTTP.AdminUser = "admin"
	}
	if c.HTTP.MaxUploadBytes <= 0 {
		c.HTTP.MaxUploadBytes = 8 << 30
	}
	if c.HTTP.AdminPasswordHash == "" && !c.HTTP.AllowUnauthenticatedAdmin {
		return c, errors.New("http.admin_password_hash must be set, or http.allow_unauthenticated_admin enabled for development")
	}

	switch c.Playback.Engine {
	case EngineMPV, EngineNull, EngineAuto:
	case "":
		c.Playback.Engine = EngineMPV
	default:
		return c, fmt.Errorf("playback.engine: unknown engine %q (want %q, %q or %q)",
			c.Playback.Engine, EngineMPV, EngineNull, EngineAuto)
	}
	if c.Playback.MPVPath == "" {
		c.Playback.MPVPath = "mpv"
	}
	if c.Playback.DefaultImageDurationSeconds <= 0 {
		c.Playback.DefaultImageDurationSeconds = 10
	}
	if c.Playback.RestartBackoffSeconds <= 0 {
		c.Playback.RestartBackoffSeconds = 2
	}
	if c.Controller.PollIntervalSeconds <= 0 {
		c.Controller.PollIntervalSeconds = 30
	}
	if c.System.ServiceName == "" {
		c.System.ServiceName = "phs-player"
	}
	return c, nil
}

// Paths returns the standard subdirectory layout under DataDir (SPEC §5.3).
func (c Config) Paths() Paths {
	return Paths{
		Data:    c.DataDir,
		Media:   filepath.Join(c.DataDir, "media"),
		Active:  filepath.Join(c.DataDir, "active"),
		Staging: filepath.Join(c.DataDir, "staging"),
		State:   filepath.Join(c.DataDir, "state"),
		Runtime: c.RuntimeDir,
	}
}

// Paths is the resolved on-disk layout.
type Paths struct {
	Data    string
	Media   string
	Active  string
	Staging string
	State   string
	Runtime string
}

// DatabaseFile is the SQLite database holding the media index and programs.
func (p Paths) DatabaseFile() string { return filepath.Join(p.State, "player.db") }

// ActiveRevisionFile is the atomically replaced pointer to the running
// program revision.
func (p Paths) ActiveRevisionFile() string { return filepath.Join(p.Active, "revision.json") }

// MPVSocket is the mpv JSON IPC socket path.
func (p Paths) MPVSocket() string { return filepath.Join(p.Runtime, "mpv.sock") }

// EnsureDirs creates the whole layout, and is safe to call on every start.
func (p Paths) EnsureDirs() error {
	for _, dir := range []string{p.Data, p.Media, p.Active, p.Staging, p.State, p.Runtime} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return nil
}
