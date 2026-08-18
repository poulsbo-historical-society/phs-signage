package program

import (
	"github.com/phs/phs-signage/player/internal/playback"
	"github.com/phs/phs-signage/shared/protocol"
)

// Playlist converts an activated revision into the resolved form the
// playback orchestrator consumes. Every item is guaranteed to have a local
// path because activation verified it.
func (r *Revision) Playlist(defaultImageSeconds int) playback.Playlist {
	pl := playback.Playlist{
		Revision:    r.Revision,
		ProgramID:   r.Program.ID,
		ProgramName: r.Program.Name,
		Source:      r.Source,
		Loop:        r.Program.Loop,
		Items:       make([]playback.Item, 0, len(r.Program.Items)),
	}
	for _, item := range r.Program.Items {
		path, ok := r.Paths[item.MediaID]
		if !ok {
			// Should not happen: activation refuses to commit a revision with
			// an unresolved item. Skipping is safer than playing nothing.
			continue
		}
		seconds := 0
		if item.Kind == protocol.KindImage {
			seconds = item.DurationSeconds
			if seconds <= 0 {
				seconds = defaultImageSeconds
			}
		}
		pl.Items = append(pl.Items, playback.Item{
			MediaID:        item.MediaID,
			MediaName:      r.Assets[item.MediaID].Name,
			Path:           path,
			Kind:           item.Kind,
			DisplaySeconds: seconds,
			Label:          item.Label,
		})
	}
	return pl
}
