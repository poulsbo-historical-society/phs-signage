package ids

import (
	"strings"
	"testing"
	"time"
)

func TestNewFormat(t *testing.T) {
	id := New("asset")
	if !strings.HasPrefix(id, "asset_") {
		t.Fatalf("missing prefix: %q", id)
	}
	if got := len(strings.TrimPrefix(id, "asset_")); got != 26 {
		t.Fatalf("ULID length = %d, want 26 (%q)", got, id)
	}
	for _, r := range strings.TrimPrefix(id, "asset_") {
		if !strings.ContainsRune(crockford, r) {
			t.Fatalf("non-crockford rune %q in %q", r, id)
		}
	}
}

func TestNewIsUnique(t *testing.T) {
	seen := make(map[string]bool, 1000)
	for i := 0; i < 1000; i++ {
		id := New("")
		if seen[id] {
			t.Fatalf("duplicate id %q at iteration %d", id, i)
		}
		seen[id] = true
	}
}

func TestULIDSortsByTime(t *testing.T) {
	base := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	earlier := newULID(base)
	later := newULID(base.Add(time.Second))
	if earlier >= later {
		t.Fatalf("expected %q < %q", earlier, later)
	}
}
