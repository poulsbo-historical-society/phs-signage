package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/phs/phs-signage/shared/protocol"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "player.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func sampleAsset(id, digest string) protocol.Asset {
	return protocol.Asset{
		ID: id, Name: id + ".mp4", Kind: protocol.KindVideo,
		Size: 1024, SHA256: digest, ContentType: "video/mp4",
	}
}

const digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const digestB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestMigrateIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "player.db")
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := s1.PutAsset(context.Background(), sampleAsset("a1", digestA)); err != nil {
		t.Fatalf("put asset: %v", err)
	}
	s1.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer s2.Close()
	if _, err := s2.Asset(context.Background(), "a1"); err != nil {
		t.Fatalf("asset lost across reopen: %v", err)
	}
}

func TestKeyValueSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "player.db")
	ctx := context.Background()

	s1, _ := Open(path)
	if err := s1.SetValue(ctx, "active_program", "p1"); err != nil {
		t.Fatalf("set: %v", err)
	}
	s1.Close()

	s2, _ := Open(path)
	defer s2.Close()
	got, err := s2.GetValue(ctx, "active_program")
	if err != nil || got != "p1" {
		t.Fatalf("GetValue = %q, %v; want p1", got, err)
	}
	if _, err := s2.GetValue(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key error = %v, want ErrNotFound", err)
	}
}

func TestAssetRoundTripAndDedup(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	if err := s.PutAsset(ctx, sampleAsset("a1", digestA)); err != nil {
		t.Fatalf("put: %v", err)
	}
	got, err := s.Asset(ctx, "a1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Name != "a1.mp4" || got.Kind != protocol.KindVideo || got.CreatedAt == "" {
		t.Fatalf("unexpected asset: %+v", got)
	}
	if _, err := s.AssetBySHA256(ctx, digestA); err != nil {
		t.Fatalf("lookup by digest: %v", err)
	}
	// A second asset with the same content must be rejected by the unique
	// index; the library relies on that to collapse duplicate uploads.
	if err := s.PutAsset(ctx, sampleAsset("a2", digestA)); err == nil {
		t.Fatal("expected duplicate digest to be rejected")
	}
}

func TestPutAssetValidates(t *testing.T) {
	s := testStore(t)
	bad := sampleAsset("a1", "not-a-digest")
	if err := s.PutAsset(context.Background(), bad); err == nil {
		t.Fatal("expected malformed digest to be rejected")
	}
}

func TestProgramRoundTripPreservesOrder(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	p := protocol.Program{
		ID: "p1", Name: "Lobby Loop", Loop: true, OperatorVisible: true,
		Items: []protocol.ProgramItem{
			{Kind: protocol.KindVideo, MediaID: "a1", SHA256: digestA},
			{Kind: protocol.KindImage, MediaID: "a2", DurationSeconds: 7, Label: "Poster"},
			{Kind: protocol.KindVideo, MediaID: "a3"},
		},
	}
	if err := s.SaveProgram(ctx, p); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := s.Program(ctx, "p1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got.Items) != 3 {
		t.Fatalf("got %d items, want 3", len(got.Items))
	}
	if got.Items[0].MediaID != "a1" || got.Items[1].MediaID != "a2" || got.Items[2].MediaID != "a3" {
		t.Fatalf("item order not preserved: %+v", got.Items)
	}
	if got.Items[1].DurationSeconds != 7 || got.Items[1].Label != "Poster" {
		t.Fatalf("item fields lost: %+v", got.Items[1])
	}
	if !got.Loop || !got.OperatorVisible || got.UpdatedAt == "" {
		t.Fatalf("program flags lost: %+v", got)
	}
}

func TestSaveProgramReplacesItems(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	p := protocol.Program{ID: "p1", Name: "One", Items: []protocol.ProgramItem{
		{Kind: protocol.KindVideo, MediaID: "a1"},
		{Kind: protocol.KindVideo, MediaID: "a2"},
	}}
	if err := s.SaveProgram(ctx, p); err != nil {
		t.Fatalf("save: %v", err)
	}
	p.Items = []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: "a9"}}
	if err := s.SaveProgram(ctx, p); err != nil {
		t.Fatalf("resave: %v", err)
	}
	got, _ := s.Program(ctx, "p1")
	if len(got.Items) != 1 || got.Items[0].MediaID != "a9" {
		t.Fatalf("stale items survived: %+v", got.Items)
	}
}

func TestProgramsListsItems(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for _, name := range []string{"Zulu", "alpha"} {
		p := protocol.Program{ID: name, Name: name, Items: []protocol.ProgramItem{
			{Kind: protocol.KindVideo, MediaID: "a1"},
		}}
		if err := s.SaveProgram(ctx, p); err != nil {
			t.Fatalf("save %s: %v", name, err)
		}
	}
	got, err := s.Programs(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d programs, want 2", len(got))
	}
	if got[0].Name != "alpha" {
		t.Fatalf("expected case-insensitive name order, got %s first", got[0].Name)
	}
	for _, p := range got {
		if len(p.Items) != 1 {
			t.Fatalf("program %s missing items", p.ID)
		}
	}
}

func TestDeleteAssetBlockedWhileReferenced(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.PutAsset(ctx, sampleAsset("a1", digestA)); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := s.SaveProgram(ctx, protocol.Program{
		ID: "p1", Name: "P", Items: []protocol.ProgramItem{{Kind: protocol.KindVideo, MediaID: "a1"}},
	}); err != nil {
		t.Fatalf("save program: %v", err)
	}
	if err := s.DeleteAsset(ctx, "a1"); err == nil {
		t.Fatal("expected referenced asset delete to fail")
	}
	if err := s.DeleteProgram(ctx, "p1"); err != nil {
		t.Fatalf("delete program: %v", err)
	}
	if err := s.DeleteAsset(ctx, "a1"); err != nil {
		t.Fatalf("delete asset after program removal: %v", err)
	}
	if err := s.DeleteAsset(ctx, "a1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

func TestAssetUsage(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	s.PutAsset(ctx, sampleAsset("a1", digestA))
	s.PutAsset(ctx, sampleAsset("a2", digestB))
	s.SaveProgram(ctx, protocol.Program{ID: "p1", Name: "P", Items: []protocol.ProgramItem{
		{Kind: protocol.KindVideo, MediaID: "a1"},
		{Kind: protocol.KindVideo, MediaID: "a1"},
	}})
	usage, err := s.AssetUsage(ctx)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage["a1"] != 2 || usage["a2"] != 0 {
		t.Fatalf("usage = %v", usage)
	}
}
