package protocol

// Source records where a program revision came from.
type Source string

const (
	// SourceLocal means the revision was created on the player itself, via
	// the Admin or Simple Mode interface.
	SourceLocal Source = "local"
	// SourceController means the revision was pushed as desired state by a
	// central controller.
	SourceController Source = "controller"
)

// DesiredState is what the controller wants a player to be doing. The player
// treats it as a goal to reconcile toward, never as an immediate command: a
// revision is only activated once every asset it references is present and
// verified locally.
type DesiredState struct {
	SchemaVersion int    `json:"schema_version"`
	PlayerID      string `json:"player_id"`
	// Revision increases monotonically per player. A player ignores a
	// revision lower than or equal to the one it already has active.
	Revision int64   `json:"revision"`
	Program  Program `json:"program"`
	// Assets carries the metadata (size, digest) needed to fetch and verify
	// everything Program references.
	Assets   []Asset `json:"assets,omitempty"`
	IssuedAt string  `json:"issued_at,omitempty"`
}

// PlaybackState is the coarse state of the playback pipeline.
type PlaybackState string

const (
	PlaybackStopped PlaybackState = "stopped"
	PlaybackPlaying PlaybackState = "playing"
	PlaybackPaused  PlaybackState = "paused"
	PlaybackError   PlaybackState = "error"
)

// PlaybackStatus is what the player is currently showing on the display.
type PlaybackStatus struct {
	State PlaybackState `json:"state"`

	ProgramID   string `json:"program_id,omitempty"`
	ProgramName string `json:"program_name,omitempty"`
	Revision    int64  `json:"revision,omitempty"`

	ItemIndex int `json:"item_index"`
	ItemCount int `json:"item_count"`

	MediaID   string    `json:"media_id,omitempty"`
	MediaName string    `json:"media_name,omitempty"`
	MediaKind MediaKind `json:"media_kind,omitempty"`

	PositionSeconds float64 `json:"position_seconds,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`

	// EngineRunning reports whether the playback subprocess (mpv) is alive.
	EngineRunning  bool   `json:"engine_running"`
	EngineRestarts int    `json:"engine_restarts"`
	EngineName     string `json:"engine_name,omitempty"`

	LastError string `json:"last_error,omitempty"`
	// ChangedAt is when State last changed, RFC3339.
	ChangedAt string `json:"changed_at,omitempty"`
}

// DiskUsage describes free space for one filesystem the player depends on.
type DiskUsage struct {
	Path        string  `json:"path"`
	TotalBytes  uint64  `json:"total_bytes"`
	FreeBytes   uint64  `json:"free_bytes"`
	UsedBytes   uint64  `json:"used_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

// NetworkInterface is one non-loopback interface and its addresses.
type NetworkInterface struct {
	Name      string   `json:"name"`
	Up        bool     `json:"up"`
	Addresses []string `json:"addresses,omitempty"`
	MAC       string   `json:"mac,omitempty"`
}

// NetworkState summarises connectivity. Note that "no network" is a normal,
// fully supported operating condition for a player.
type NetworkState struct {
	Hostname   string             `json:"hostname,omitempty"`
	Interfaces []NetworkInterface `json:"interfaces,omitempty"`
	// HasAddress is true when at least one non-loopback address is assigned.
	HasAddress bool `json:"has_address"`
}

// DisplayStatus reports a connected/disconnected HDMI (DRM) connector.
type DisplayStatus struct {
	Connector string `json:"connector"`
	Status    string `json:"status"`
	Mode      string `json:"mode,omitempty"`
}

// BuildInfo identifies the running software.
type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit,omitempty"`
	BuildDate string `json:"build_date,omitempty"`
	GoVersion string `json:"go_version,omitempty"`
	Platform  string `json:"platform,omitempty"`
}

// HealthLevel is a rolled-up assessment of player health.
type HealthLevel string

const (
	HealthOK       HealthLevel = "ok"
	HealthDegraded HealthLevel = "degraded"
	HealthError    HealthLevel = "error"
)

// Health is the diagnostic snapshot exposed by the player (P-008).
type Health struct {
	Level HealthLevel `json:"level"`
	// Issues explains any non-ok level in operator-readable terms.
	Issues []string `json:"issues,omitempty"`

	ServiceUptimeSeconds int64 `json:"service_uptime_seconds"`
	SystemUptimeSeconds  int64 `json:"system_uptime_seconds,omitempty"`

	Build BuildInfo    `json:"build"`
	Disks []DiskUsage  `json:"disks,omitempty"`
	Net   NetworkState `json:"network"`

	// TemperatureCelsius is nil where the platform does not expose it.
	TemperatureCelsius *float64        `json:"temperature_celsius,omitempty"`
	Displays           []DisplayStatus `json:"displays,omitempty"`

	MediaCount   int   `json:"media_count"`
	MediaBytes   int64 `json:"media_bytes"`
	ProgramCount int   `json:"program_count"`

	// LastControllerContact is empty when no controller is configured.
	LastControllerContact string `json:"last_controller_contact,omitempty"`
	ControllerConfigured  bool   `json:"controller_configured"`

	CollectedAt string `json:"collected_at"`
}

// ObservedState is what the player reports about itself. It is reported
// independently of desired state (C-002) and is meaningful even when no
// controller has ever been configured.
type ObservedState struct {
	SchemaVersion int    `json:"schema_version"`
	PlayerID      string `json:"player_id"`
	PlayerName    string `json:"player_name,omitempty"`
	ReportedAt    string `json:"reported_at"`

	// ActiveRevision is the revision currently on the display.
	ActiveRevision int64 `json:"active_revision"`
	// DesiredRevision is the highest revision the player has been told about,
	// which may exceed ActiveRevision while assets are still downloading.
	DesiredRevision int64  `json:"desired_revision"`
	ActiveSource    Source `json:"active_source,omitempty"`

	Playback PlaybackStatus `json:"playback"`
	Health   Health         `json:"health"`
}
