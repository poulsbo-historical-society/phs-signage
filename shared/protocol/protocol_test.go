package protocol

import "testing"

func TestKindForFilename(t *testing.T) {
	cases := []struct {
		name string
		kind MediaKind
		ok   bool
	}{
		{"Logging in Poulsbo.MP4", KindVideo, true},
		{"poster.jpeg", KindImage, true},
		{"notes.txt", "", false},
		{"noext", "", false},
	}
	for _, c := range cases {
		kind, ct, ok := KindForFilename(c.name)
		if ok != c.ok || kind != c.kind {
			t.Errorf("KindForFilename(%q) = %q,%v; want %q,%v", c.name, kind, ok, c.kind, c.ok)
		}
		if ok && ct == "" {
			t.Errorf("KindForFilename(%q) returned empty content type", c.name)
		}
	}
}

func TestValidSHA256(t *testing.T) {
	good := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if !ValidSHA256(good) {
		t.Error("expected valid digest to pass")
	}
	for _, bad := range []string{"", good[:63], good[:63] + "g", "E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855"} {
		if ValidSHA256(bad) {
			t.Errorf("expected %q to be rejected", bad)
		}
	}
}

func TestProgramValidate(t *testing.T) {
	p := Program{ID: "p1", Name: "Lobby", Items: []ProgramItem{{Kind: KindVideo, MediaID: "a1"}}}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid program rejected: %v", err)
	}
	p.Items = nil
	if err := p.Validate(); err == nil {
		t.Fatal("empty program accepted")
	}
}

func TestProgramItemDuration(t *testing.T) {
	if got := (ProgramItem{Kind: KindVideo, DurationSeconds: 5}).Duration(); got != 0 {
		t.Errorf("video duration = %d, want 0", got)
	}
	if got := (ProgramItem{Kind: KindImage}).Duration(); got != DefaultImageDurationSeconds {
		t.Errorf("default image duration = %d, want %d", got, DefaultImageDurationSeconds)
	}
	if got := (ProgramItem{Kind: KindImage, DurationSeconds: 3}).Duration(); got != 3 {
		t.Errorf("image duration = %d, want 3", got)
	}
}

func TestRequiredMediaIDs(t *testing.T) {
	p := Program{Items: []ProgramItem{{MediaID: "b"}, {MediaID: "a"}, {MediaID: "b"}}}
	got := p.RequiredMediaIDs()
	if len(got) != 2 || got[0] != "b" || got[1] != "a" {
		t.Errorf("RequiredMediaIDs = %v, want [b a]", got)
	}
}
