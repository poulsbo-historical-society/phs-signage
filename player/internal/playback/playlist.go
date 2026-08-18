package playback

import "github.com/phs/phs-signage/shared/protocol"

// Item is one resolved entry of a playlist: a local file that is known to
// exist, plus how to display it. Resolution happens before the orchestrator
// ever sees it, which is why the orchestrator holds no reference to the media
// library or the database.
type Item struct {
	MediaID   string
	MediaName string
	// Path is an absolute path to a verified local file.
	Path string
	Kind protocol.MediaKind
	// DisplaySeconds applies to images; 0 for video.
	DisplaySeconds int
	Label          string
}

// Playlist is an activated program, resolved to local files and ready to
// play. The zero value is an empty playlist, which means "show nothing".
type Playlist struct {
	Revision    int64
	ProgramID   string
	ProgramName string
	Source      protocol.Source
	Loop        bool
	Items       []Item
}

// Empty reports whether there is anything to play.
func (p Playlist) Empty() bool { return len(p.Items) == 0 }
