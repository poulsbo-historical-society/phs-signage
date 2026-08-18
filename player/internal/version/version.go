// Package version exposes build identification for health reporting and the
// Admin UI. Values are injected at link time by scripts/build.sh.
package version

import (
	"runtime"
	"runtime/debug"

	"github.com/phs/phs-signage/shared/protocol"
)

var (
	// Version is the release version, e.g. "0.1.0".
	Version = "dev"
	// Commit is the git revision the binary was built from.
	Commit = ""
	// BuildDate is an RFC3339 build timestamp.
	BuildDate = ""
)

// Info returns the build identification reported over the API.
func Info() protocol.BuildInfo {
	commit := Commit
	if commit == "" {
		commit = vcsRevision()
	}
	return protocol.BuildInfo{
		Version:   Version,
		Commit:    commit,
		BuildDate: BuildDate,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
}

// vcsRevision recovers the commit from the embedded build info when the
// linker flags were not supplied (e.g. a plain `go build`).
func vcsRevision() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			if len(s.Value) > 12 {
				return s.Value[:12]
			}
			return s.Value
		}
	}
	return ""
}
