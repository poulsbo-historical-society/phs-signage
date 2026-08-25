package health

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/shared/protocol"
)

func testCollector(t *testing.T) *Collector {
	t.Helper()
	cfg := config.Default()
	cfg.PlayerID = "test"
	cfg.DataDir = t.TempDir()
	cfg.RuntimeDir = filepath.Join(cfg.DataDir, "run")
	return New(cfg, time.Now().Add(-90*time.Second))
}

func TestCollectPopulatesBasics(t *testing.T) {
	c := testCollector(t)
	c.Stats = func(context.Context) LibraryStats {
		return LibraryStats{MediaCount: 3, MediaBytes: 1234, ProgramCount: 2}
	}
	h := c.Collect(context.Background(), protocol.PlaybackStatus{
		State: protocol.PlaybackPlaying, ItemCount: 3, EngineRunning: true, EngineName: "mpv",
	})

	if h.ServiceUptimeSeconds < 89 {
		t.Errorf("service uptime = %d, want about 90", h.ServiceUptimeSeconds)
	}
	if h.Build.Version == "" || h.Build.Platform == "" {
		t.Errorf("build info missing: %+v", h.Build)
	}
	if len(h.Disks) != 1 || h.Disks[0].TotalBytes == 0 {
		t.Errorf("disk usage missing: %+v", h.Disks)
	}
	if h.MediaCount != 3 || h.MediaBytes != 1234 || h.ProgramCount != 2 {
		t.Errorf("library stats not folded in: %+v", h)
	}
	if h.CollectedAt == "" {
		t.Error("collected_at is empty")
	}
	if h.ControllerConfigured {
		t.Error("no controller is configured, but health says otherwise")
	}
}

func TestCollectDegradesQuietlyOnAWorkstation(t *testing.T) {
	// No thermal zone, no DRM connectors: these must be absent, not fatal.
	c := testCollector(t)
	c.cfg.System.ThermalFile = filepath.Join(t.TempDir(), "nope")
	c.cfg.System.DRMDir = filepath.Join(t.TempDir(), "nope")

	h := c.Collect(context.Background(), protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true})
	if h.TemperatureCelsius != nil {
		t.Errorf("temperature should be absent, got %v", *h.TemperatureCelsius)
	}
	if len(h.Displays) != 0 {
		t.Errorf("displays should be absent, got %v", h.Displays)
	}
}

func TestTemperatureAndDisplaysAreRead(t *testing.T) {
	c := testCollector(t)

	thermal := filepath.Join(t.TempDir(), "temp")
	os.WriteFile(thermal, []byte("58312\n"), 0o644)
	c.cfg.System.ThermalFile = thermal

	drm := t.TempDir()
	connector := filepath.Join(drm, "card1-HDMI-A-1")
	os.MkdirAll(connector, 0o755)
	os.WriteFile(filepath.Join(connector, "status"), []byte("connected\n"), 0o644)
	os.WriteFile(filepath.Join(connector, "modes"), []byte("1920x1080\n1280x720\n"), 0o644)
	// Non-connector entries in the same directory must be ignored.
	os.MkdirAll(filepath.Join(drm, "card1"), 0o755)
	c.cfg.System.DRMDir = drm

	h := c.Collect(context.Background(), protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true})
	if h.TemperatureCelsius == nil || *h.TemperatureCelsius < 58 || *h.TemperatureCelsius > 59 {
		t.Fatalf("temperature = %v, want about 58.3", h.TemperatureCelsius)
	}
	if len(h.Displays) != 1 {
		t.Fatalf("displays = %+v, want one connector", h.Displays)
	}
	if h.Displays[0].Connector != "HDMI-A-1" || h.Displays[0].Status != "connected" || h.Displays[0].Mode != "1920x1080" {
		t.Fatalf("display = %+v", h.Displays[0])
	}
}

func TestConnectorName(t *testing.T) {
	cases := map[string]string{
		"card0-HDMI-A-1":  "HDMI-A-1",
		"card1-DP-2":      "DP-2",
		"card10-HDMI-A-2": "HDMI-A-2",
		"renderD128":      "renderD128",
	}
	for in, want := range cases {
		if got := connectorName(in); got != want {
			t.Errorf("connectorName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAssessRollsUpPlaybackState(t *testing.T) {
	base := protocol.Health{Net: protocol.NetworkState{HasAddress: true}}

	cases := []struct {
		name     string
		playback protocol.PlaybackStatus
		want     protocol.HealthLevel
	}{
		{"playing", protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 2, EngineRunning: true}, protocol.HealthOK},
		{"paused", protocol.PlaybackStatus{State: protocol.PlaybackPaused, ItemCount: 2, EngineRunning: true}, protocol.HealthDegraded},
		// Stopped is degraded rather than an error: an administrator may have
		// stopped it deliberately, and /health returning 503 would page
		// someone for a decision a human just made.
		{"stopped with a program", protocol.PlaybackStatus{State: protocol.PlaybackStopped, ItemCount: 2, EngineRunning: true}, protocol.HealthDegraded},
		{"no program at all", protocol.PlaybackStatus{State: protocol.PlaybackStopped}, protocol.HealthDegraded},
		{"error", protocol.PlaybackStatus{State: protocol.PlaybackError, ItemCount: 2, EngineRunning: true}, protocol.HealthError},
	}
	for _, c := range cases {
		level, issues := assess(base, c.playback)
		if level != c.want {
			t.Errorf("%s: level = %s, want %s (issues: %v)", c.name, level, c.want, issues)
		}
	}
}

func TestAssessTreatsMissingNetworkAsDegradedNotError(t *testing.T) {
	// P-002: a player with no network is doing its job, not failing.
	h := protocol.Health{Net: protocol.NetworkState{HasAddress: false}}
	level, issues := assess(h, protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true})
	if level != protocol.HealthDegraded {
		t.Fatalf("level = %s, want degraded", level)
	}
	if len(issues) == 0 {
		t.Fatal("the missing network should still be reported")
	}
}

func TestAssessFlagsFullDiskAndDeadEngine(t *testing.T) {
	full := protocol.Health{
		Net:   protocol.NetworkState{HasAddress: true},
		Disks: []protocol.DiskUsage{{Path: "/var/lib/phs-player", UsedPercent: 96}},
	}
	if level, _ := assess(full, protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true}); level != protocol.HealthError {
		t.Errorf("a 96%% full disk = %s, want error", level)
	}

	nearlyFull := full
	nearlyFull.Disks = []protocol.DiskUsage{{Path: "/x", UsedPercent: 88}}
	if level, _ := assess(nearlyFull, protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true}); level != protocol.HealthDegraded {
		t.Errorf("an 88%% full disk = %s, want degraded", level)
	}

	ok := protocol.Health{Net: protocol.NetworkState{HasAddress: true}}
	if level, _ := assess(ok, protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: false}); level != protocol.HealthError {
		t.Error("a dead engine with a loaded program should be an error")
	}
}

func TestAssessFlagsDisconnectedDisplay(t *testing.T) {
	// The single most common real-world fault, and the one an operator can
	// actually fix, so it has to be stated in those words.
	h := protocol.Health{
		Net: protocol.NetworkState{HasAddress: true},
		Displays: []protocol.DisplayStatus{
			{Connector: "HDMI-A-1", Status: "disconnected"},
			{Connector: "Writeback-1", Status: "unknown"},
		},
	}
	level, issues := assess(h, protocol.PlaybackStatus{State: protocol.PlaybackError, ItemCount: 1, EngineRunning: true})
	if level != protocol.HealthError {
		t.Fatalf("level = %s, want error", level)
	}
	if !containsSubstring(issues, "no display is connected") {
		t.Fatalf("issues = %v, want one naming the disconnected display", issues)
	}

	// With a screen attached the same check must stay quiet.
	h.Displays[0].Status = "connected"
	_, issues = assess(h, protocol.PlaybackStatus{State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true})
	if containsSubstring(issues, "no display is connected") {
		t.Fatalf("issues = %v, want nothing about displays", issues)
	}
}

func containsSubstring(items []string, want string) bool {
	for _, item := range items {
		if strings.Contains(item, want) {
			return true
		}
	}
	return false
}

func TestAssessFlagsSimulatedEngine(t *testing.T) {
	h := protocol.Health{Net: protocol.NetworkState{HasAddress: true}}
	level, issues := assess(h, protocol.PlaybackStatus{
		State: protocol.PlaybackPlaying, ItemCount: 1, EngineRunning: true, EngineName: "null",
	})
	if level != protocol.HealthDegraded {
		t.Fatalf("level = %s, want degraded when nothing reaches a display", level)
	}
	if len(issues) == 0 {
		t.Fatal("the simulated engine should be called out explicitly")
	}
}
