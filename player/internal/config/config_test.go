package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRequiresIdentity(t *testing.T) {
	cfg := Default()
	cfg.HTTP.AllowUnauthenticatedAdmin = true
	if _, err := cfg.Validate(); err == nil {
		t.Fatal("expected a configuration with no player_id to be rejected")
	}
	cfg.PlayerID = "front-gallery"
	out, err := cfg.Validate()
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if out.PlayerName != "front-gallery" {
		t.Errorf("player_name should default to the id, got %q", out.PlayerName)
	}
}

// The single most important configuration invariant: a player must not come
// up with the destructive routes open unless someone said so explicitly.
func TestValidateRefusesOpenAdminByDefault(t *testing.T) {
	cfg := Default()
	cfg.PlayerID = "p"
	_, err := cfg.Validate()
	if err == nil {
		t.Fatal("expected a configuration with no admin credential to be rejected")
	}
	if !strings.Contains(err.Error(), "admin_password_hash") {
		t.Errorf("error should name the missing setting, got %q", err)
	}

	cfg.HTTP.AllowUnauthenticatedAdmin = true
	if _, err := cfg.Validate(); err != nil {
		t.Fatalf("the explicit development override should be accepted: %v", err)
	}
}

func TestValidateNormalises(t *testing.T) {
	cfg := Default()
	cfg.PlayerID = "p"
	cfg.HTTP.AllowUnauthenticatedAdmin = true
	cfg.DataDir = "relative/data"
	cfg.RuntimeDir = ""
	cfg.HTTP.Listen = ""
	cfg.HTTP.MaxUploadBytes = 0
	cfg.Playback.Engine = ""
	cfg.Playback.DefaultImageDurationSeconds = 0

	out, err := cfg.Validate()
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if !filepath.IsAbs(out.DataDir) {
		t.Errorf("data_dir was not made absolute: %q", out.DataDir)
	}
	if out.RuntimeDir != filepath.Join(out.DataDir, "run") {
		t.Errorf("runtime_dir = %q", out.RuntimeDir)
	}
	if out.HTTP.Listen != ":8080" || out.HTTP.MaxUploadBytes <= 0 {
		t.Errorf("http defaults not applied: %+v", out.HTTP)
	}
	if out.Playback.Engine != EngineMPV || out.Playback.DefaultImageDurationSeconds != 10 {
		t.Errorf("playback defaults not applied: %+v", out.Playback)
	}
}

func TestValidateRejectsUnknownEngine(t *testing.T) {
	cfg := Default()
	cfg.PlayerID = "p"
	cfg.HTTP.AllowUnauthenticatedAdmin = true
	cfg.Playback.Engine = "vlc"
	if _, err := cfg.Validate(); err == nil {
		t.Fatal("expected an unknown engine to be rejected")
	}
}

func TestLoadOptionalMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.json")
	if _, err := Load(missing, true); err != nil {
		t.Fatalf("an optional missing file should not be an error: %v", err)
	}
	if _, err := Load(missing, false); err == nil {
		t.Fatal("a required missing file should be an error")
	}
}

func TestLoadLayersOverDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{
      "player_id": "front-gallery",
      "http": {"listen": ":9090", "admin_password_hash": "x"},
      "playback": {"mpv_args": ["--vo=gpu"]}
    }`), 0o600)

	cfg, err := Load(path, false)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.PlayerID != "front-gallery" || cfg.HTTP.Listen != ":9090" {
		t.Errorf("explicit values not applied: %+v", cfg)
	}
	// Unset fields keep their defaults rather than becoming zero.
	if cfg.DataDir != "/var/lib/phs-player" || cfg.Playback.Engine != EngineMPV {
		t.Errorf("defaults were lost: data_dir=%q engine=%q", cfg.DataDir, cfg.Playback.Engine)
	}
	// A nested object replaces only the keys it names.
	if len(cfg.Playback.MPVArgs) != 1 || cfg.Playback.AutoStart != true {
		t.Errorf("nested defaults were lost: %+v", cfg.Playback)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	// Catching a typo at startup is far better than silently ignoring it and
	// leaving an operator wondering why a setting has no effect.
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"player_id":"p","playbck":{"engine":"mpv"}}`), 0o600)
	if _, err := Load(path, false); err == nil {
		t.Fatal("expected a misspelled key to be rejected")
	}
}

func TestPathsLayout(t *testing.T) {
	cfg := Default()
	cfg.DataDir = t.TempDir()
	cfg.RuntimeDir = filepath.Join(cfg.DataDir, "run")
	p := cfg.Paths()

	if err := p.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	for _, dir := range []string{p.Media, p.Active, p.Staging, p.State, p.Runtime} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Errorf("%s was not created", dir)
		}
	}
	// Re-running must be harmless; provisioning and startup both call it.
	if err := p.EnsureDirs(); err != nil {
		t.Fatalf("second EnsureDirs: %v", err)
	}
	if filepath.Dir(p.DatabaseFile()) != p.State {
		t.Errorf("database is not in the state directory: %s", p.DatabaseFile())
	}
	if filepath.Dir(p.ActiveRevisionFile()) != p.Active {
		t.Errorf("active revision pointer is not in the active directory: %s", p.ActiveRevisionFile())
	}
}

func TestControllerEnabled(t *testing.T) {
	if (ControllerConfig{}).Enabled() {
		t.Error("an empty controller config should be disabled")
	}
	if !(ControllerConfig{URL: "https://controller.local"}).Enabled() {
		t.Error("a configured controller should be enabled")
	}
	if (ControllerConfig{URL: "   "}).Enabled() {
		t.Error("whitespace should not count as a configured controller")
	}
}
