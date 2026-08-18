package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/store"
	"github.com/phs/phs-signage/shared/protocol"
)

func testLibrary(t *testing.T) (*Library, *store.Store, config.Paths) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.RuntimeDir = filepath.Join(cfg.DataDir, "run")
	paths := cfg.Paths()
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	st, err := store.Open(paths.DatabaseFile())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return New(paths, st), st, paths
}

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestIngestStoresContentAddressed(t *testing.T) {
	lib, _, paths := testLibrary(t)
	ctx := context.Background()
	body := "pretend this is an mp4"

	res, err := lib.Ingest(ctx, "Logging in Poulsbo.mp4", strings.NewReader(body))
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if res.Duplicate {
		t.Fatal("first ingest reported as duplicate")
	}
	a := res.Asset
	if a.SHA256 != digestOf(body) {
		t.Fatalf("digest = %s, want %s", a.SHA256, digestOf(body))
	}
	if a.Size != int64(len(body)) || a.Kind != protocol.KindVideo || a.ContentType != "video/mp4" {
		t.Fatalf("unexpected asset metadata: %+v", a)
	}
	want := filepath.Join(paths.Media, a.SHA256[:2], a.SHA256)
	if lib.Path(a) != want {
		t.Fatalf("Path = %s, want %s", lib.Path(a), want)
	}
	got, err := os.ReadFile(want)
	if err != nil || string(got) != body {
		t.Fatalf("stored bytes wrong: %q, %v", got, err)
	}
	if err := lib.Verify(a, true); err != nil {
		t.Fatalf("verify after ingest: %v", err)
	}
}

func TestIngestLeavesStagingEmpty(t *testing.T) {
	lib, _, paths := testLibrary(t)
	if _, err := lib.Ingest(context.Background(), "clip.mp4", strings.NewReader("data")); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	entries, err := os.ReadDir(paths.Staging)
	if err != nil {
		t.Fatalf("read staging: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging not cleaned: %v", entries)
	}
}

func TestIngestDeduplicatesIdenticalContent(t *testing.T) {
	lib, st, _ := testLibrary(t)
	ctx := context.Background()

	first, err := lib.Ingest(ctx, "one.mp4", strings.NewReader("same bytes"))
	if err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	second, err := lib.Ingest(ctx, "two-renamed.mp4", strings.NewReader("same bytes"))
	if err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	if !second.Duplicate {
		t.Fatal("expected second ingest to be reported as duplicate")
	}
	if second.Asset.ID != first.Asset.ID {
		t.Fatalf("duplicate got new id %s (first %s)", second.Asset.ID, first.Asset.ID)
	}
	assets, _ := st.Assets(ctx)
	if len(assets) != 1 {
		t.Fatalf("library has %d assets, want 1", len(assets))
	}
}

func TestIngestRejectsUnsupportedAndEmpty(t *testing.T) {
	lib, _, paths := testLibrary(t)
	ctx := context.Background()

	if _, err := lib.Ingest(ctx, "notes.txt", strings.NewReader("x")); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("txt ingest error = %v, want ErrUnsupportedType", err)
	}
	if _, err := lib.Ingest(ctx, "empty.mp4", strings.NewReader("")); err == nil {
		t.Fatal("expected empty file to be rejected")
	}
	entries, _ := os.ReadDir(paths.Staging)
	if len(entries) != 0 {
		t.Fatalf("failed ingest left staging files: %v", entries)
	}
}

func TestIngestCancelledLeavesNoAsset(t *testing.T) {
	lib, st, paths := testLibrary(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := lib.Ingest(ctx, "clip.mp4", strings.NewReader("data")); err == nil {
		t.Fatal("expected cancelled ingest to fail")
	}
	assets, _ := st.Assets(context.Background())
	if len(assets) != 0 {
		t.Fatalf("cancelled ingest indexed %d assets", len(assets))
	}
	entries, _ := os.ReadDir(paths.Staging)
	if len(entries) != 0 {
		t.Fatalf("cancelled ingest left staging files: %v", entries)
	}
}

func TestVerifyDetectsCorruption(t *testing.T) {
	lib, _, _ := testLibrary(t)
	ctx := context.Background()
	res, err := lib.Ingest(ctx, "clip.mp4", strings.NewReader("original bytes"))
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	path := lib.Path(res.Asset)

	// Same length, different content: only a digest check can catch this.
	if err := os.WriteFile(path, []byte("modified bytes"), 0o644); err != nil {
		t.Fatalf("corrupt file: %v", err)
	}
	if err := lib.Verify(res.Asset, false); err != nil {
		t.Fatalf("size-only verify should pass: %v", err)
	}
	if err := lib.Verify(res.Asset, true); err == nil {
		t.Fatal("digest verify should have detected corruption")
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := lib.Verify(res.Asset, false); err == nil {
		t.Fatal("verify should have detected a missing file")
	}
}

func TestResolveReportsMissingAndMismatched(t *testing.T) {
	lib, _, _ := testLibrary(t)
	ctx := context.Background()
	res, _ := lib.Ingest(ctx, "clip.mp4", strings.NewReader("bytes"))

	prog := protocol.Program{ID: "p", Name: "P", Items: []protocol.ProgramItem{
		{Kind: protocol.KindVideo, MediaID: res.Asset.ID, SHA256: res.Asset.SHA256},
	}}
	assets, problems := lib.Resolve(ctx, prog, true)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if _, ok := assets[res.Asset.ID]; !ok {
		t.Fatal("resolved asset missing from map")
	}

	prog.Items = append(prog.Items, protocol.ProgramItem{Kind: protocol.KindVideo, MediaID: "asset_missing"})
	if _, problems = lib.Resolve(ctx, prog, false); len(problems) != 1 {
		t.Fatalf("expected 1 problem for missing media, got %v", problems)
	}

	// A program pinning a different digest must not resolve.
	prog.Items = []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: res.Asset.ID, SHA256: digestOf("something else")}}
	if _, problems = lib.Resolve(ctx, prog, false); len(problems) != 1 {
		t.Fatalf("expected checksum mismatch problem, got %v", problems)
	}
}

func TestDeleteRemovesBytes(t *testing.T) {
	lib, _, _ := testLibrary(t)
	ctx := context.Background()
	res, _ := lib.Ingest(ctx, "clip.mp4", strings.NewReader("bytes"))
	path := lib.Path(res.Asset)

	if err := lib.Delete(ctx, res.Asset.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("asset bytes still present: %v", err)
	}
	if err := lib.Delete(ctx, res.Asset.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

func TestCollectGarbageRemovesOrphans(t *testing.T) {
	lib, _, paths := testLibrary(t)
	ctx := context.Background()
	res, _ := lib.Ingest(ctx, "keep.mp4", strings.NewReader("keep me"))

	orphanDigest := digestOf("orphan")
	orphanDir := filepath.Join(paths.Media, orphanDigest[:2])
	os.MkdirAll(orphanDir, 0o755)
	orphan := filepath.Join(orphanDir, orphanDigest)
	os.WriteFile(orphan, []byte("orphan"), 0o644)

	removed, freed, err := lib.CollectGarbage(ctx)
	if err != nil {
		t.Fatalf("gc: %v", err)
	}
	if removed != 1 || freed != int64(len("orphan")) {
		t.Fatalf("gc removed %d files freeing %d bytes, want 1/%d", removed, freed, len("orphan"))
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan survived gc")
	}
	if err := lib.Verify(res.Asset, true); err != nil {
		t.Fatalf("gc damaged a live asset: %v", err)
	}
}

func TestCleanStagingRespectsAge(t *testing.T) {
	lib, _, paths := testLibrary(t)
	fresh := filepath.Join(paths.Staging, "fresh.part")
	stale := filepath.Join(paths.Staging, "stale.part")
	os.WriteFile(fresh, []byte("x"), 0o644)
	os.WriteFile(stale, []byte("x"), 0o644)
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stale, old, old)

	removed, err := lib.CleanStaging(time.Hour)
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d, want 1", removed)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("clean removed a fresh staging file")
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":   "passwd",
		`C:\videos\clip.mp4`: "clip.mp4",
		"  spaced.mp4  ":     "spaced.mp4",
		"":                   "upload",
		"..":                 "upload",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}
