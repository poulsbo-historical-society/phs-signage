package program

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/media"
	"github.com/phs/phs-signage/player/internal/store"
	"github.com/phs/phs-signage/shared/protocol"
)

type harness struct {
	act   *Activator
	lib   *media.Library
	store *store.Store
	paths config.Paths
}

func newHarness(t *testing.T) *harness {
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
	lib := media.New(paths, st)
	return &harness{act: NewActivator(paths, lib, st), lib: lib, store: st, paths: paths}
}

func (h *harness) ingest(t *testing.T, name, body string) protocol.Asset {
	t.Helper()
	res, err := h.lib.Ingest(context.Background(), name, strings.NewReader(body))
	if err != nil {
		t.Fatalf("ingest %s: %v", name, err)
	}
	return res.Asset
}

func (h *harness) saveProgram(t *testing.T, p protocol.Program) protocol.Program {
	t.Helper()
	if err := h.store.SaveProgram(context.Background(), p); err != nil {
		t.Fatalf("save program: %v", err)
	}
	return p
}

func TestActivateWritesAtomicRevision(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a1 := h.ingest(t, "one.mp4", "video one")
	a2 := h.ingest(t, "poster.png", "image bytes")

	p := h.saveProgram(t, protocol.Program{
		ID: "p1", Name: "Gallery Loop", Loop: true,
		Items: []protocol.ProgramItem{
			{Kind: protocol.KindVideo, MediaID: a1.ID, SHA256: a1.SHA256},
			{Kind: protocol.KindImage, MediaID: a2.ID, DurationSeconds: 6},
		},
	})

	rev, err := h.act.Activate(ctx, p, protocol.SourceLocal)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	if rev.Revision != 1 {
		t.Fatalf("first revision = %d, want 1", rev.Revision)
	}
	if rev.Source != protocol.SourceLocal || rev.ActivatedAt == "" {
		t.Fatalf("revision metadata missing: %+v", rev)
	}
	if got := rev.Paths[a1.ID]; got != h.lib.Path(a1) {
		t.Fatalf("path for %s = %q, want %q", a1.ID, got, h.lib.Path(a1))
	}

	// The pointer must be readable on its own, without the database.
	reread, err := h.act.Active()
	if err != nil {
		t.Fatalf("read active: %v", err)
	}
	if reread.Revision != 1 || reread.Program.ID != "p1" || len(reread.Program.Items) != 2 {
		t.Fatalf("active revision wrong: %+v", reread)
	}

	// Nothing may be left behind in staging.
	entries, _ := os.ReadDir(h.paths.Staging)
	if len(entries) != 0 {
		t.Fatalf("staging not empty after activation: %v", entries)
	}
}

func TestActivateRefusesMissingMediaAndKeepsPrevious(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	good := h.ingest(t, "good.mp4", "good bytes")

	first := h.saveProgram(t, protocol.Program{
		ID: "p1", Name: "Good", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: good.ID}},
	})
	if _, err := h.act.Activate(ctx, first, protocol.SourceLocal); err != nil {
		t.Fatalf("activate first: %v", err)
	}

	broken := protocol.Program{
		ID: "p2", Name: "Broken", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: "asset_missing"}},
	}
	_, err := h.act.Activate(ctx, broken, protocol.SourceLocal)
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("activate broken = %v, want *ValidationError", err)
	}
	if len(verr.Problems) == 0 {
		t.Fatal("validation error carried no problems")
	}

	// P-004: the previous revision must be untouched.
	active, err := h.act.Active()
	if err != nil {
		t.Fatalf("read active: %v", err)
	}
	if active.Program.ID != "p1" {
		t.Fatalf("active program = %s, want p1", active.Program.ID)
	}
}

func TestActivateRefusesWhenBytesVanish(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	asset := h.ingest(t, "clip.mp4", "bytes")
	p := protocol.Program{ID: "p1", Name: "P", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: asset.ID}}}

	if err := os.Remove(h.lib.Path(asset)); err != nil {
		t.Fatalf("remove asset: %v", err)
	}
	if _, err := h.act.Activate(ctx, p, protocol.SourceLocal); err == nil {
		t.Fatal("expected activation to fail when the file is gone")
	}
	if _, err := h.act.Active(); !errors.Is(err, ErrNoActiveProgram) {
		t.Fatalf("Active() = %v, want ErrNoActiveProgram", err)
	}
}

func TestDeepVerifyCatchesCorruption(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	asset := h.ingest(t, "clip.mp4", "original")
	p := protocol.Program{ID: "p1", Name: "P", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: asset.ID}}}

	// Same size, different bytes: only a digest check can see this.
	if err := os.WriteFile(h.lib.Path(asset), []byte("modified"), 0o644); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, err := h.act.Activate(ctx, p, protocol.SourceLocal); err != nil {
		t.Fatalf("size-only activation should succeed: %v", err)
	}

	h.act.DeepVerify = true
	if _, err := h.act.Activate(ctx, p, protocol.SourceLocal); err == nil {
		t.Fatal("deep verification should have rejected the corrupt asset")
	}
}

func TestRevisionNumbersIncrease(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	asset := h.ingest(t, "clip.mp4", "bytes")
	p := protocol.Program{ID: "p1", Name: "P", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: asset.ID}}}

	var last int64
	for i := 0; i < 3; i++ {
		rev, err := h.act.Activate(ctx, p, protocol.SourceLocal)
		if err != nil {
			t.Fatalf("activate %d: %v", i, err)
		}
		if rev.Revision <= last {
			t.Fatalf("revision %d did not increase past %d", rev.Revision, last)
		}
		last = rev.Revision
	}
}

func TestActivateExplicitRejectsStaleRevision(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	asset := h.ingest(t, "clip.mp4", "bytes")
	p := protocol.Program{ID: "p1", Name: "P", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: asset.ID}}}

	if _, err := h.act.ActivateExplicit(ctx, 47, p, protocol.SourceController); err != nil {
		t.Fatalf("activate 47: %v", err)
	}
	if _, err := h.act.ActivateExplicit(ctx, 47, p, protocol.SourceController); err == nil {
		t.Fatal("re-activating the same revision should be rejected")
	}
	if _, err := h.act.ActivateExplicit(ctx, 12, p, protocol.SourceController); err == nil {
		t.Fatal("activating an older revision should be rejected")
	}
	// A subsequent local activation must not reuse a number below 47.
	rev, err := h.act.Activate(ctx, p, protocol.SourceLocal)
	if err != nil {
		t.Fatalf("local activate: %v", err)
	}
	if rev.Revision <= 47 {
		t.Fatalf("local revision %d did not move past the controller revision 47", rev.Revision)
	}
}

func TestDeactivate(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	asset := h.ingest(t, "clip.mp4", "bytes")
	p := protocol.Program{ID: "p1", Name: "P", Loop: true,
		Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: asset.ID}}}
	h.act.Activate(ctx, p, protocol.SourceLocal)

	if err := h.act.Deactivate(); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if _, err := h.act.Active(); !errors.Is(err, ErrNoActiveProgram) {
		t.Fatalf("Active() = %v, want ErrNoActiveProgram", err)
	}
	// Deactivating twice is not an error.
	if err := h.act.Deactivate(); err != nil {
		t.Fatalf("second deactivate: %v", err)
	}
}

func TestCleanStagedRevisions(t *testing.T) {
	h := newHarness(t)
	stale := filepath.Join(h.paths.Staging, "revision-9.json")
	other := filepath.Join(h.paths.Staging, "upload.part")
	os.WriteFile(stale, []byte("{}"), 0o644)
	os.WriteFile(other, []byte("x"), 0o644)

	n, err := h.act.CleanStagedRevisions()
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	if n != 1 {
		t.Fatalf("removed %d, want 1", n)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("clean removed an unrelated staging file")
	}
}

func TestPlaylistConversion(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	video := h.ingest(t, "clip.mp4", "video")
	image := h.ingest(t, "poster.png", "image")
	p := protocol.Program{ID: "p1", Name: "Mixed", Loop: true, Items: []protocol.ProgramItem{
		{Kind: protocol.KindVideo, MediaID: video.ID},
		{Kind: protocol.KindImage, MediaID: image.ID, DurationSeconds: 4},
		{Kind: protocol.KindImage, MediaID: image.ID},
	}}
	rev, err := h.act.Activate(ctx, p, protocol.SourceLocal)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}

	pl := rev.Playlist(9)
	if len(pl.Items) != 3 || !pl.Loop || pl.ProgramName != "Mixed" {
		t.Fatalf("playlist wrong: %+v", pl)
	}
	if pl.Items[0].DisplaySeconds != 0 {
		t.Errorf("video got a display duration: %d", pl.Items[0].DisplaySeconds)
	}
	if pl.Items[1].DisplaySeconds != 4 {
		t.Errorf("explicit image duration = %d, want 4", pl.Items[1].DisplaySeconds)
	}
	if pl.Items[2].DisplaySeconds != 9 {
		t.Errorf("default image duration = %d, want 9", pl.Items[2].DisplaySeconds)
	}
	if pl.Items[0].MediaName != "clip.mp4" || pl.Items[0].Path == "" {
		t.Errorf("item metadata missing: %+v", pl.Items[0])
	}
}
