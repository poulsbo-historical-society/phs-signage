// Package ids generates the sortable, opaque identifiers used for assets and
// programs.
//
// The format follows ULID (48-bit millisecond timestamp + 80 bits of
// randomness, Crockford base32) so that IDs sort chronologically and can be
// generated independently by a player and a controller without collision.
// It is implemented here rather than pulled in as a dependency because it is
// twenty lines and the player deliberately keeps its dependency surface small.
package ids

import (
	"crypto/rand"
	"encoding/binary"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// New returns a new 26-character ULID with the given prefix, e.g.
// New("asset") -> "asset_01J8Z9...".
func New(prefix string) string {
	id := newULID(time.Now())
	if prefix == "" {
		return id
	}
	return prefix + "_" + id
}

func newULID(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	// 48-bit big-endian timestamp.
	binary.BigEndian.PutUint64(b[:8], ms<<16)
	if _, err := rand.Read(b[6:]); err != nil {
		// crypto/rand does not fail on any platform we support; if it ever
		// does, a non-unique ID is worse than a panic at generation time.
		panic("ids: crypto/rand unavailable: " + err.Error())
	}

	// Encode 128 bits as 26 base32 characters (130 bits, top 2 unused).
	out := make([]byte, 26)
	var bits, acc uint32
	pos := 25
	for i := 15; i >= 0; i-- {
		acc |= uint32(b[i]) << bits
		bits += 8
		for bits >= 5 {
			out[pos] = crockford[acc&0x1f]
			pos--
			acc >>= 5
			bits -= 5
		}
	}
	if pos >= 0 {
		out[pos] = crockford[acc&0x1f]
	}
	return string(out)
}
