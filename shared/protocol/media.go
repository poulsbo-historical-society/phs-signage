package protocol

import (
	"fmt"
	"path"
	"strings"
)

// MediaKind classifies how an asset is played back.
type MediaKind string

const (
	KindVideo MediaKind = "video"
	KindImage MediaKind = "image"
)

// Valid reports whether k is a kind this system knows how to play.
func (k MediaKind) Valid() bool {
	return k == KindVideo || k == KindImage
}

// Asset describes an immutable media file. Assets are identified by ID and
// verified by SHA-256; the display Name is metadata only and never used to
// locate the file on disk.
type Asset struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Kind        MediaKind `json:"kind"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	ContentType string    `json:"content_type"`
	// CreatedAt is an RFC3339 timestamp recorded by whichever side first
	// ingested the asset.
	CreatedAt string `json:"created_at,omitempty"`
}

// Validate checks the invariants every asset record must satisfy.
func (a Asset) Validate() error {
	switch {
	case a.ID == "":
		return fmt.Errorf("asset: empty id")
	case a.Name == "":
		return fmt.Errorf("asset %s: empty name", a.ID)
	case !a.Kind.Valid():
		return fmt.Errorf("asset %s: unknown kind %q", a.ID, a.Kind)
	case a.Size <= 0:
		return fmt.Errorf("asset %s: non-positive size %d", a.ID, a.Size)
	case !ValidSHA256(a.SHA256):
		return fmt.Errorf("asset %s: malformed sha256 %q", a.ID, a.SHA256)
	}
	return nil
}

// ValidSHA256 reports whether s is a lowercase hex-encoded SHA-256 digest.
func ValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// KindForFilename guesses a MediaKind from a filename extension. It returns
// ok=false for extensions the player will not attempt to play.
func KindForFilename(name string) (kind MediaKind, contentType string, ok bool) {
	ext := strings.ToLower(path.Ext(name))
	if ct, found := videoTypes[ext]; found {
		return KindVideo, ct, true
	}
	if ct, found := imageTypes[ext]; found {
		return KindImage, ct, true
	}
	return "", "", false
}

var videoTypes = map[string]string{
	".mp4":  "video/mp4",
	".m4v":  "video/x-m4v",
	".mov":  "video/quicktime",
	".mkv":  "video/x-matroska",
	".webm": "video/webm",
	".avi":  "video/x-msvideo",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".ts":   "video/mp2t",
}

var imageTypes = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".bmp":  "image/bmp",
	".webp": "image/webp",
	".tif":  "image/tiff",
	".tiff": "image/tiff",
}
