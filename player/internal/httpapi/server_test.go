package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phs/phs-signage/player/internal/app"
	"github.com/phs/phs-signage/player/internal/auth"
	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/playback"
	"github.com/phs/phs-signage/player/internal/system"
	"github.com/phs/phs-signage/shared/protocol"
)

const testPassword = "museum-secret"

type testEnv struct {
	t       *testing.T
	handler http.Handler
	app     *app.App
}

// newTestEnv builds a fully wired player with the simulated engine and an
// admin password configured, so the privilege boundary is exercised for real
// rather than being assumed.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	hash, err := auth.Hash(testPassword)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	cfg := config.Default()
	cfg.PlayerID = "test-player"
	cfg.PlayerName = "Test Player"
	cfg.DataDir = t.TempDir()
	cfg.RuntimeDir = filepath.Join(cfg.DataDir, "run")
	cfg.HTTP.AdminPasswordHash = hash
	cfg.Playback.Engine = config.EngineNull
	cfg.System.SystemctlPath = ""
	cfg, err = cfg.Validate()
	if err != nil {
		t.Fatalf("validate config: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := playback.NewNull(log)
	engine.VideoDuration = time.Hour // never advance on its own during a test

	application, err := app.New(app.Options{
		Config: cfg, Logger: log, Engine: engine,
		System: system.Unavailable{Reason: "test host"},
	})
	if err != nil {
		t.Fatalf("new app: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { application.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
		application.Close()
	})

	server, err := NewServer(application, log)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return &testEnv{t: t, handler: server.Handler(), app: application}
}

type reqOption func(*http.Request)

func asAdmin(r *http.Request) { r.SetBasicAuth("admin", testPassword) }

func withOrigin(r *http.Request) {
	r.Header.Set("Origin", "http://"+r.Host)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
}

func (e *testEnv) do(method, path string, body io.Reader, opts ...reqOption) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, body)
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) postForm(path string, values url.Values, opts ...reqOption) *httptest.ResponseRecorder {
	e.t.Helper()
	opts = append([]reqOption{func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}}, opts...)
	return e.do(http.MethodPost, path, strings.NewReader(values.Encode()), append(opts, withOrigin)...)
}

func (e *testEnv) postJSON(path, body string, opts ...reqOption) *httptest.ResponseRecorder {
	e.t.Helper()
	opts = append([]reqOption{func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
	}}, opts...)
	return e.do(http.MethodPost, path, strings.NewReader(body), append(opts, withOrigin)...)
}

// upload puts a file into the media library and returns its asset ID.
func (e *testEnv) upload(name, content string) string {
	e.t.Helper()
	var buf strings.Builder
	writer := multipart.NewWriter(&stringWriter{&buf})
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		e.t.Fatalf("create form file: %v", err)
	}
	part.Write([]byte(content))
	writer.Close()

	rec := e.do(http.MethodPost, "/api/v1/media", strings.NewReader(buf.String()),
		func(r *http.Request) { r.Header.Set("Content-Type", writer.FormDataContentType()) },
		asAdmin, withOrigin)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		e.t.Fatalf("upload %s: status %d: %s", name, rec.Code, rec.Body.String())
	}
	var out struct {
		Asset protocol.Asset `json:"asset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("decode upload response: %v", err)
	}
	return out.Asset.ID
}

type stringWriter struct{ b *strings.Builder }

func (w *stringWriter) Write(p []byte) (int, error) { return w.b.Write(p) }

// createProgram saves a program and returns its ID.
func (e *testEnv) createProgram(name string, operatorVisible bool, assetIDs ...string) string {
	e.t.Helper()
	items := make([]protocol.ProgramItem, 0, len(assetIDs))
	for _, id := range assetIDs {
		items = append(items, protocol.ProgramItem{Kind: protocol.KindVideo, MediaID: id})
	}
	body, _ := json.Marshal(protocol.Program{
		Name: name, Loop: true, OperatorVisible: operatorVisible, Items: items,
	})
	rec := e.postJSON("/api/v1/programs", string(body), asAdmin)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("create program: status %d: %s", rec.Code, rec.Body.String())
	}
	var saved protocol.Program
	json.Unmarshal(rec.Body.Bytes(), &saved)
	return saved.ID
}

// --- privilege separation (SPEC §9) -----------------------------------------

func TestAdminRoutesRequireCredentials(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{
		"/admin", "/admin/media", "/admin/programs", "/admin/programs/new", "/admin/diagnostics",
		"/api/v1/media",
	} {
		rec := e.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without credentials = %d, want 401", path, rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("GET %s did not challenge for credentials", path)
		}
		if rec := e.do(http.MethodGet, path, nil, asAdmin); rec.Code != http.StatusOK {
			t.Errorf("GET %s with credentials = %d, want 200: %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestDestructiveActionsRequireAdmin(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("clip.mp4", "video bytes")
	prog := e.createProgram("Gallery", true, asset)

	cases := []struct{ method, path string }{
		{http.MethodPost, "/api/v1/media"},
		{http.MethodDelete, "/api/v1/media/" + asset},
		{http.MethodPost, "/api/v1/programs"},
		{http.MethodDelete, "/api/v1/programs/" + prog},
		{http.MethodPost, "/api/v1/programs/" + prog + "/activate"},
		{http.MethodPost, "/api/v1/playback/stop"},
		{http.MethodPost, "/api/v1/system/reboot"},
		{http.MethodPost, "/api/v1/maintenance/collect-garbage"},
		{http.MethodPost, "/admin/media/" + asset + "/delete"},
		{http.MethodPost, "/admin/system/reboot"},
	}
	for _, c := range cases {
		rec := e.do(c.method, c.path, nil, withOrigin)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials = %d, want 401", c.method, c.path, rec.Code)
		}
	}
}

func TestWrongPasswordIsRejected(t *testing.T) {
	e := newTestEnv(t)
	rec := e.do(http.MethodGet, "/admin", nil, func(r *http.Request) {
		r.SetBasicAuth("admin", "not the password")
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d, want 401", rec.Code)
	}
}

func TestSimpleModeIsReachableWithoutCredentials(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{"/", "/simple", "/healthz", "/api/v1/status", "/api/v1/health", "/api/v1/playback"} {
		rec := e.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK && rec.Code != http.StatusFound && rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want it to be reachable", path, rec.Code)
		}
	}
}

func TestSimpleModeCannotSelectUnapprovedProgram(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("clip.mp4", "video bytes")
	hidden := e.createProgram("Staff only", false, asset)
	approved := e.createProgram("Gallery loop", true, asset)

	rec := e.postJSON("/api/v1/operator/program", `{"program_id":"`+hidden+`"}`)
	if rec.Code == http.StatusOK {
		t.Fatal("an operator was allowed to select a program that is not approved for Simple Mode")
	}
	rec = e.postJSON("/api/v1/operator/program", `{"program_id":"`+approved+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator could not select an approved program: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.app.PlaybackStatus().ProgramID; got != approved {
		t.Fatalf("active program = %q, want %q", got, approved)
	}
}

func TestUnapprovedProgramsHiddenFromOperatorListing(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("clip.mp4", "bytes")
	e.createProgram("Staff only", false, asset)
	e.createProgram("Gallery loop", true, asset)

	var out struct {
		Programs []protocol.Program `json:"programs"`
	}
	json.Unmarshal(e.do(http.MethodGet, "/api/v1/programs", nil).Body.Bytes(), &out)
	if len(out.Programs) != 1 || out.Programs[0].Name != "Gallery loop" {
		t.Fatalf("operator listing = %+v, want only the approved program", out.Programs)
	}

	json.Unmarshal(e.do(http.MethodGet, "/api/v1/programs", nil, asAdmin).Body.Bytes(), &out)
	if len(out.Programs) != 2 {
		t.Fatalf("admin listing has %d programs, want 2", len(out.Programs))
	}
}

func TestSimpleModePageHasNoDestructiveControls(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("clip.mp4", "bytes")
	e.createProgram("Gallery loop", true, asset)

	body := e.do(http.MethodGet, "/simple", nil).Body.String()
	for _, forbidden := range []string{
		"/admin/media", "/admin/system", "/admin/maintenance", "/admin/programs/", "delete",
	} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(forbidden)) {
			t.Errorf("Simple Mode page references %q, which it must not expose", forbidden)
		}
	}
}

func TestCrossSiteRequestsRejected(t *testing.T) {
	e := newTestEnv(t)
	rec := e.do(http.MethodPost, "/simple/restart", nil, func(r *http.Request) {
		r.Header.Set("Origin", "http://evil.example")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d, want 403", rec.Code)
	}
}

// --- media ------------------------------------------------------------------

func TestUploadListAndDeleteMedia(t *testing.T) {
	e := newTestEnv(t)
	id := e.upload("Logging in Poulsbo.mp4", "some video bytes")

	rec := e.do(http.MethodGet, "/api/v1/media", nil, asAdmin)
	var listing struct {
		Assets []protocol.Asset `json:"assets"`
	}
	json.Unmarshal(rec.Body.Bytes(), &listing)
	if len(listing.Assets) != 1 || listing.Assets[0].ID != id {
		t.Fatalf("listing = %+v", listing.Assets)
	}

	rec = e.do(http.MethodGet, "/api/v1/media/"+id+"/content", nil, asAdmin)
	if rec.Code != http.StatusOK || rec.Body.String() != "some video bytes" {
		t.Fatalf("content = %d %q", rec.Code, rec.Body.String())
	}

	rec = e.do(http.MethodDelete, "/api/v1/media/"+id, nil, asAdmin, withOrigin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestUploadRejectsUnsupportedType(t *testing.T) {
	e := newTestEnv(t)
	var buf strings.Builder
	writer := multipart.NewWriter(&stringWriter{&buf})
	part, _ := writer.CreateFormFile("file", "notes.txt")
	part.Write([]byte("hello"))
	writer.Close()

	rec := e.do(http.MethodPost, "/api/v1/media", strings.NewReader(buf.String()),
		func(r *http.Request) { r.Header.Set("Content-Type", writer.FormDataContentType()) },
		asAdmin, withOrigin)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("upload of a .txt = %d, want 415: %s", rec.Code, rec.Body.String())
	}
}

func TestDeleteMediaRefusedWhileInUse(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("clip.mp4", "bytes")
	e.createProgram("Gallery", true, asset)

	rec := e.do(http.MethodDelete, "/api/v1/media/"+asset, nil, asAdmin, withOrigin)
	if rec.Code == http.StatusNoContent {
		t.Fatal("deleting media that a program uses should be refused")
	}
}

// --- programs and activation ------------------------------------------------

func TestActivateProgramStartsPlayback(t *testing.T) {
	e := newTestEnv(t)
	a1 := e.upload("one.mp4", "one")
	a2 := e.upload("two.mp4", "two")
	prog := e.createProgram("Gallery", true, a1, a2)

	rec := e.postJSON("/api/v1/programs/"+prog+"/activate", "", asAdmin)
	if rec.Code != http.StatusOK {
		t.Fatalf("activate = %d: %s", rec.Code, rec.Body.String())
	}
	status := e.app.PlaybackStatus()
	if status.State != protocol.PlaybackPlaying || status.ItemCount != 2 || status.MediaName != "one.mp4" {
		t.Fatalf("playback status = %+v", status)
	}
}

func TestActivationFailureKeepsPreviousProgram(t *testing.T) {
	e := newTestEnv(t)
	good := e.upload("good.mp4", "good bytes")
	broken := e.upload("broken.mp4", "broken bytes")
	goodProg := e.createProgram("Good", true, good)
	brokenProg := e.createProgram("Broken", true, broken)

	if rec := e.postJSON("/api/v1/programs/"+goodProg+"/activate", "", asAdmin); rec.Code != http.StatusOK {
		t.Fatalf("activate good = %d", rec.Code)
	}

	// Remove the bytes the second program needs, the way a bad SD card would.
	assets, _ := e.app.Assets(context.Background())
	for _, a := range assets {
		if a.Name == "broken.mp4" {
			os.Remove(e.app.Library().Path(a))
		}
	}

	rec := e.postJSON("/api/v1/programs/"+brokenProg+"/activate", "", asAdmin)
	if rec.Code != http.StatusConflict {
		t.Fatalf("activate broken = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var apiErr apiError
	json.Unmarshal(rec.Body.Bytes(), &apiErr)
	if len(apiErr.Problems) == 0 {
		t.Error("the failure did not report which asset was the problem")
	}

	// P-004: the good program must still be on the display.
	if got := e.app.PlaybackStatus().ProgramID; got != goodProg {
		t.Fatalf("active program = %q, want the previously good program", got)
	}
	if e.app.ActiveRevision().Program.ID != goodProg {
		t.Fatal("the on-disk revision was replaced by a failed activation")
	}
}

func TestPlaybackActions(t *testing.T) {
	e := newTestEnv(t)
	a1 := e.upload("one.mp4", "one")
	a2 := e.upload("two.mp4", "two")
	prog := e.createProgram("Gallery", true, a1, a2)
	e.postJSON("/api/v1/programs/"+prog+"/activate", "", asAdmin)

	steps := []struct {
		action string
		want   protocol.PlaybackState
	}{
		{"pause", protocol.PlaybackPaused},
		{"resume", protocol.PlaybackPlaying},
		{"stop", protocol.PlaybackStopped},
		{"play", protocol.PlaybackPlaying},
		{"next", protocol.PlaybackPlaying},
		{"restart", protocol.PlaybackPlaying},
	}
	for _, step := range steps {
		rec := e.postJSON("/api/v1/playback/"+step.action, "", asAdmin)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", step.action, rec.Code, rec.Body.String())
		}
		if got := e.app.PlaybackStatus().State; got != step.want {
			t.Fatalf("state after %s = %s, want %s", step.action, got, step.want)
		}
	}
	if got := e.app.PlaybackStatus().ItemIndex; got != 0 {
		t.Fatalf("index after restart = %d, want 0", got)
	}
	if rec := e.postJSON("/api/v1/playback/nonsense", "", asAdmin); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown action = %d, want 400", rec.Code)
	}
}

func TestSystemActionsRefusedOnUnsupportedHost(t *testing.T) {
	e := newTestEnv(t)
	if rec := e.postJSON("/api/v1/system/reboot", "", asAdmin); rec.Code != http.StatusForbidden {
		t.Fatalf("reboot on a host without systemctl = %d, want 403", rec.Code)
	}
}

// --- HTML forms -------------------------------------------------------------

func TestProgramEditorFormRoundTrip(t *testing.T) {
	e := newTestEnv(t)
	video := e.upload("clip.mp4", "video")
	image := e.upload("poster.png", "image")

	form := url.Values{}
	form.Set("name", "Front Window")
	form.Set("loop", "1")
	form.Set("operator_visible", "1")
	form.Add("item_media", "video:"+video)
	form.Add("item_duration", "")
	form.Add("item_label", "")
	form.Add("item_media", "image:"+image)
	form.Add("item_duration", "7")
	form.Add("item_label", "Exhibit poster")
	// A blank spare row must simply be ignored.
	form.Add("item_media", "")
	form.Add("item_duration", "")
	form.Add("item_label", "")

	rec := e.postForm("/admin/programs/save", form, asAdmin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	location := rec.Header().Get("Location")
	if strings.Contains(location, "error=") {
		t.Fatalf("save reported an error: %s", location)
	}

	programs, _ := e.app.Programs(context.Background())
	if len(programs) != 1 {
		t.Fatalf("got %d programs, want 1", len(programs))
	}
	p := programs[0]
	if p.Name != "Front Window" || !p.Loop || !p.OperatorVisible {
		t.Fatalf("program fields wrong: %+v", p)
	}
	if len(p.Items) != 2 {
		t.Fatalf("got %d items, want the two filled rows: %+v", len(p.Items), p.Items)
	}
	if p.Items[0].Kind != protocol.KindVideo || p.Items[0].MediaID != video {
		t.Errorf("item 0 = %+v", p.Items[0])
	}
	if p.Items[1].Kind != protocol.KindImage || p.Items[1].DurationSeconds != 7 || p.Items[1].Label != "Exhibit poster" {
		t.Errorf("item 1 = %+v", p.Items[1])
	}
}

func TestProgramEditorRejectsEmptyProgram(t *testing.T) {
	e := newTestEnv(t)
	form := url.Values{}
	form.Set("name", "Nothing")
	form.Add("item_media", "")

	rec := e.postForm("/admin/programs/save", form, asAdmin)
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatalf("expected an error redirect, got %s", rec.Header().Get("Location"))
	}
}

func TestSimpleModeFormsWork(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("clip.mp4", "bytes")
	prog := e.createProgram("Gallery", true, asset)

	rec := e.postForm("/simple/program", url.Values{"program_id": {prog}})
	if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatalf("simple program switch: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if e.app.PlaybackStatus().ProgramID != prog {
		t.Fatal("the program was not switched")
	}

	if rec := e.postForm("/simple/pause", url.Values{"paused": {"true"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("simple pause = %d", rec.Code)
	}
	if got := e.app.PlaybackStatus().State; got != protocol.PlaybackPaused {
		t.Fatalf("state = %s, want paused", got)
	}
	if rec := e.postForm("/simple/restart", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("simple restart = %d", rec.Code)
	}
}

// --- pages render -----------------------------------------------------------

func TestPagesRenderWithContent(t *testing.T) {
	e := newTestEnv(t)
	asset := e.upload("Logging in Poulsbo.mp4", "bytes")
	prog := e.createProgram("Main Gallery Loop", true, asset)
	e.postJSON("/api/v1/programs/"+prog+"/activate", "", asAdmin)

	cases := map[string][]string{
		"/simple":                 {"Main Gallery Loop", "Choose what to show"},
		"/admin":                  {"Now playing", "Main Gallery Loop", "Logging in Poulsbo.mp4"},
		"/admin/media":            {"Logging in Poulsbo.mp4", "Add media"},
		"/admin/programs":         {"Main Gallery Loop", "New program"},
		"/admin/programs/" + prog: {"Main Gallery Loop", "Items"},
		"/admin/programs/new":     {"New program", "Program name"},
		"/admin/diagnostics":      {"Diagnostics", "Health", "Configuration"},
	}
	for path, wants := range cases {
		rec := e.do(http.MethodGet, path, nil, asAdmin)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", path, rec.Code)
			continue
		}
		body := rec.Body.String()
		if !strings.Contains(body, "</html>") {
			t.Errorf("GET %s produced a truncated page", path)
		}
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s does not mention %q", path, want)
			}
		}
	}
	// The admin password hash must never leak into a rendered page.
	for _, path := range []string{"/admin", "/admin/diagnostics", "/api/v1/status"} {
		if strings.Contains(e.do(http.MethodGet, path, nil, asAdmin).Body.String(), "pbkdf2-sha256$") {
			t.Errorf("GET %s leaked the admin password hash", path)
		}
	}
}

func TestStaticAssetsAreEmbedded(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{"/static/app.css", "/static/app.js", "/static/confirm.js"} {
		rec := e.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("GET %s = %d, %d bytes", path, rec.Code, rec.Body.Len())
		}
	}
}

func TestUnconfiguredAdminFailsClosed(t *testing.T) {
	// A configuration with neither a password nor the development override
	// must refuse admin access rather than allow it.
	s := &Server{cfg: config.HTTPConfig{}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	handler := s.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the handler ran without any credential configured")
	})
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}
