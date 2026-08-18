// Package protocol defines the wire types shared by the player and the
// (future) central controller.
//
// The types here are deliberately free of any player- or controller-specific
// behaviour: they describe *what* a player should be doing (desired state) and
// *what it is actually doing* (observed state), plus the media/program model
// both sides agree on.
//
// Compatibility rules:
//
//   - Every payload carries SchemaVersion.
//   - Fields are only ever added, never repurposed. Removed fields are kept
//     as reserved and ignored.
//   - The player must tolerate unknown fields from a newer controller, and a
//     controller must tolerate a player reporting an older SchemaVersion.
package protocol

// SchemaVersion is the version of the player<->controller wire format
// implemented by this package. Bump on breaking changes only.
const SchemaVersion = 1
