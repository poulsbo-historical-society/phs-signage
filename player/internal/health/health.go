// Package health assembles the diagnostic snapshot required by P-008.
//
// Every source is optional and degrades quietly: a workstation has no
// thermal zone and no DRM connectors, and a player with no network is in a
// perfectly normal operating state, not a failed one.
package health

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/version"
	"github.com/phs/phs-signage/shared/protocol"
)

// LibraryStats is the media-library summary folded into health.
type LibraryStats struct {
	MediaCount   int
	MediaBytes   int64
	ProgramCount int
}

// Collector gathers health information for one player.
type Collector struct {
	cfg     config.Config
	started time.Time

	// Stats returns current library counts. It is a function so health does
	// not have to hold a database handle.
	Stats func(ctx context.Context) LibraryStats
	// LastControllerContact returns the time of the last successful
	// controller exchange, or the zero time if there has been none.
	LastControllerContact func() time.Time
}

// New returns a Collector for cfg. started is the service start time.
func New(cfg config.Config, started time.Time) *Collector {
	return &Collector{cfg: cfg, started: started}
}

// Collect builds the current health snapshot. It never returns an error:
// a diagnostic that cannot be read is reported as absent, because health
// reporting must not itself be a failure mode.
func (c *Collector) Collect(ctx context.Context, playback protocol.PlaybackStatus) protocol.Health {
	now := time.Now()
	h := protocol.Health{
		Level:                protocol.HealthOK,
		ServiceUptimeSeconds: int64(now.Sub(c.started).Seconds()),
		SystemUptimeSeconds:  systemUptimeSeconds(),
		Build:                version.Info(),
		Net:                  networkState(),
		CollectedAt:          now.UTC().Format(time.RFC3339),
		ControllerConfigured: c.cfg.Controller.Enabled(),
	}
	paths := c.cfg.Paths()
	if usage, err := diskUsage(paths.Data); err == nil {
		h.Disks = append(h.Disks, usage)
	}
	if temp, ok := cpuTemperature(c.cfg.System.ThermalFile); ok {
		h.TemperatureCelsius = &temp
	}
	h.Displays = displays(c.cfg.System.DRMDir)

	if c.Stats != nil {
		stats := c.Stats(ctx)
		h.MediaCount = stats.MediaCount
		h.MediaBytes = stats.MediaBytes
		h.ProgramCount = stats.ProgramCount
	}
	if c.LastControllerContact != nil {
		if t := c.LastControllerContact(); !t.IsZero() {
			h.LastControllerContact = t.UTC().Format(time.RFC3339)
		}
	}

	h.Level, h.Issues = assess(h, playback)
	return h
}

// assess rolls the raw numbers up into something an operator can act on.
// Deliberately conservative: only conditions that actually affect the display
// or are about to are treated as problems.
func assess(h protocol.Health, playback protocol.PlaybackStatus) (protocol.HealthLevel, []string) {
	var issues []string
	level := protocol.HealthOK
	raise := func(l protocol.HealthLevel, msg string) {
		issues = append(issues, msg)
		if l == protocol.HealthError || level == protocol.HealthOK {
			level = l
		}
	}

	switch playback.State {
	case protocol.PlaybackError:
		raise(protocol.HealthError, "playback is in an error state: "+playback.LastError)
	case protocol.PlaybackStopped:
		if playback.ItemCount > 0 {
			raise(protocol.HealthDegraded, "a program is loaded but playback is stopped")
		} else {
			raise(protocol.HealthDegraded, "no program is active")
		}
	case protocol.PlaybackPaused:
		raise(protocol.HealthDegraded, "playback is paused")
	}
	if playback.ItemCount > 0 && !playback.EngineRunning {
		raise(protocol.HealthError, "the playback engine is not running")
	}
	// Correlate a playback failure with the connector state, because "no
	// display is connected" is a far more actionable sentence for a museum
	// volunteer than anything mpv says about DRM primary nodes.
	if len(h.Displays) > 0 && !anyDisplayConnected(h.Displays) {
		level := protocol.HealthDegraded
		if playback.State == protocol.PlaybackError {
			level = protocol.HealthError
		}
		raise(level, "no display is connected to any video output")
	}
	if playback.EngineName == "null" {
		raise(protocol.HealthDegraded, "the simulated playback engine is in use; nothing is being shown on a display")
	}
	if playback.EngineRestarts > 0 {
		raise(protocol.HealthDegraded, fmt.Sprintf("the playback engine has restarted %d time(s)", playback.EngineRestarts))
	}

	for _, d := range h.Disks {
		switch {
		case d.UsedPercent >= 95:
			raise(protocol.HealthError, fmt.Sprintf("%s is %.0f%% full", d.Path, d.UsedPercent))
		case d.UsedPercent >= 85:
			raise(protocol.HealthDegraded, fmt.Sprintf("%s is %.0f%% full", d.Path, d.UsedPercent))
		}
	}
	if h.TemperatureCelsius != nil && *h.TemperatureCelsius >= 80 {
		raise(protocol.HealthDegraded, fmt.Sprintf("CPU temperature is %.0f°C", *h.TemperatureCelsius))
	}
	// Loss of network is explicitly not an error: the player is required to
	// keep running without it (P-002). It is still worth surfacing, because
	// it is why the Admin UI may be unreachable from elsewhere.
	if !h.Net.HasAddress {
		raise(protocol.HealthDegraded, "no network address is assigned")
	}
	return level, issues
}

// anyDisplayConnected reports whether at least one connector has a screen on
// it. Writeback and similar virtual connectors report "unknown" and are not
// evidence either way.
func anyDisplayConnected(displays []protocol.DisplayStatus) bool {
	for _, d := range displays {
		if d.Status == "connected" {
			return true
		}
	}
	return false
}

func diskUsage(path string) (protocol.DiskUsage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return protocol.DiskUsage{}, err
	}
	blockSize := uint64(st.Bsize)
	total := uint64(st.Blocks) * blockSize
	// Available (not Free) is what a non-root process can actually use.
	free := uint64(st.Bavail) * blockSize
	used := total - uint64(st.Bfree)*blockSize
	usage := protocol.DiskUsage{Path: path, TotalBytes: total, FreeBytes: free, UsedBytes: used}
	if total > 0 {
		usage.UsedPercent = float64(used) / float64(total) * 100
	}
	return usage, nil
}

func systemUptimeSeconds() int64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return int64(secs)
}

func networkState() protocol.NetworkState {
	state := protocol.NetworkState{}
	state.Hostname, _ = os.Hostname()

	ifaces, err := net.Interfaces()
	if err != nil {
		return state
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		entry := protocol.NetworkInterface{
			Name: iface.Name,
			Up:   iface.Flags&net.FlagUp != 0,
			MAC:  iface.HardwareAddr.String(),
		}
		addrs, err := iface.Addrs()
		if err == nil {
			for _, addr := range addrs {
				ip, _, err := net.ParseCIDR(addr.String())
				if err != nil || ip.IsLinkLocalUnicast() {
					continue
				}
				entry.Addresses = append(entry.Addresses, addr.String())
				state.HasAddress = true
			}
		}
		state.Interfaces = append(state.Interfaces, entry)
	}
	sort.Slice(state.Interfaces, func(i, j int) bool { return state.Interfaces[i].Name < state.Interfaces[j].Name })
	return state
}

// cpuTemperature reads the thermal zone exposed by the Pi's kernel. The value
// is in millidegrees Celsius.
// connectorName turns "card0-HDMI-A-1" into "HDMI-A-1".
func connectorName(entry string) string {
	if !strings.HasPrefix(entry, "card") {
		return entry
	}
	rest := entry[len("card"):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '-' {
			return rest[i+1:]
		}
		if rest[i] < '0' || rest[i] > '9' {
			break
		}
	}
	return entry
}

func cpuTemperature(path string) (float64, bool) {
	if path == "" {
		return 0, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	milli, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
	if err != nil {
		return 0, false
	}
	return milli / 1000, true
}

// displays reports the state of each DRM connector, which is how HDMI
// connection status is visible on a Pi running without a desktop.
func displays(drmDir string) []protocol.DisplayStatus {
	if drmDir == "" {
		return nil
	}
	entries, err := os.ReadDir(drmDir)
	if err != nil {
		return nil
	}
	var out []protocol.DisplayStatus
	for _, e := range entries {
		name := e.Name()
		if !strings.Contains(name, "-") {
			continue // card0, version, etc.
		}
		statusPath := filepath.Join(drmDir, name, "status")
		status, err := os.ReadFile(statusPath)
		if err != nil {
			continue
		}
		display := protocol.DisplayStatus{
			// Entries are named "card<N>-<connector>"; operators care about
			// the connector, not which card it hangs off.
			Connector: connectorName(name),
			Status:    strings.TrimSpace(string(status)),
		}
		if mode, err := os.ReadFile(filepath.Join(drmDir, name, "modes")); err == nil {
			if first, _, ok := strings.Cut(strings.TrimSpace(string(mode)), "\n"); ok || first != "" {
				display.Mode = first
			}
		}
		out = append(out, display)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Connector < out[j].Connector })
	return out
}
