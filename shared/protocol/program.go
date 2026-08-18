package protocol

import "fmt"

// DefaultImageDurationSeconds is used for image items that do not carry an
// explicit duration.
const DefaultImageDurationSeconds = 10

// ProgramItem is one entry in a program's ordered playlist.
type ProgramItem struct {
	Kind    MediaKind `json:"kind"`
	MediaID string    `json:"media_id"`
	// SHA256 pins the exact bytes this item expects. The player refuses to
	// activate a program whose local asset does not match.
	SHA256 string `json:"sha256"`
	// DurationSeconds applies to image items. Zero means
	// DefaultImageDurationSeconds. It is ignored for video.
	DurationSeconds int `json:"duration_seconds,omitempty"`
	// Label is optional display text for operator UIs.
	Label string `json:"label,omitempty"`
}

// Duration returns the effective on-screen duration for an image item in
// seconds, or 0 for items that play to their natural end.
func (it ProgramItem) Duration() int {
	if it.Kind != KindImage {
		return 0
	}
	if it.DurationSeconds > 0 {
		return it.DurationSeconds
	}
	return DefaultImageDurationSeconds
}

// Program is an ordered, looping sequence of media items.
type Program struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Items []ProgramItem `json:"items"`
	// Loop repeats the program indefinitely once the last item ends.
	Loop bool `json:"loop"`
	// OperatorVisible marks the program as approved for selection from the
	// restricted Simple Mode interface.
	OperatorVisible bool   `json:"operator_visible"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

// Validate checks structural invariants. It does not check that the referenced
// assets exist locally; that is the media library's job.
func (p Program) Validate() error {
	if p.ID == "" {
		return fmt.Errorf("program: empty id")
	}
	if p.Name == "" {
		return fmt.Errorf("program %s: empty name", p.ID)
	}
	if len(p.Items) == 0 {
		return fmt.Errorf("program %s: no items", p.ID)
	}
	for i, it := range p.Items {
		if !it.Kind.Valid() {
			return fmt.Errorf("program %s item %d: unknown kind %q", p.ID, i, it.Kind)
		}
		if it.MediaID == "" {
			return fmt.Errorf("program %s item %d: empty media_id", p.ID, i)
		}
		if it.SHA256 != "" && !ValidSHA256(it.SHA256) {
			return fmt.Errorf("program %s item %d: malformed sha256", p.ID, i)
		}
		if it.DurationSeconds < 0 {
			return fmt.Errorf("program %s item %d: negative duration", p.ID, i)
		}
	}
	return nil
}

// RequiredMediaIDs returns the distinct asset IDs the program needs, in first
// use order.
func (p Program) RequiredMediaIDs() []string {
	seen := make(map[string]bool, len(p.Items))
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		if !seen[it.MediaID] {
			seen[it.MediaID] = true
			out = append(out, it.MediaID)
		}
	}
	return out
}
