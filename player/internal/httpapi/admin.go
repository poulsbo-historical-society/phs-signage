package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/phs/phs-signage/player/internal/ids"
	"github.com/phs/phs-signage/player/internal/playback"
	"github.com/phs/phs-signage/player/internal/program"
	"github.com/phs/phs-signage/player/internal/system"
	"github.com/phs/phs-signage/player/internal/version"
	"github.com/phs/phs-signage/shared/protocol"
)

// dashboardView is the Admin overview page (P-006).
type dashboardView struct {
	State    protocol.ObservedState
	Playlist playback.Playlist
	Active   *program.Revision
	Programs []protocol.Program
	Caps     system.Capabilities
	Build    protocol.BuildInfo
	Engine   string
}

func (s *Server) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := s.app.ObservedState(ctx)
	playlist, _ := s.app.CurrentPlaylist(ctx)
	programs, err := s.app.Programs(ctx)
	if err != nil {
		s.log.Error("could not list programs", "error", err)
	}
	s.render(w, r, "dashboard", pageData{
		Title:   "Overview",
		Section: "dashboard",
		Data: dashboardView{
			State:    state,
			Playlist: playlist,
			Active:   s.app.ActiveRevision(),
			Programs: programs,
			Caps:     s.app.System().Capabilities(),
			Build:    version.Info(),
			Engine:   state.Playback.EngineName,
		},
	})
}

// --- media ------------------------------------------------------------------

type mediaRow struct {
	Asset protocol.Asset
	Uses  int
}

type mediaView struct {
	Rows       []mediaRow
	TotalBytes int64
	Disk       *protocol.DiskUsage
	MaxUpload  int64
}

func (s *Server) handleAdminMedia(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	assets, err := s.app.Assets(ctx)
	if err != nil {
		s.render(w, r, "media", pageData{Title: "Media", Section: "media", Error: err.Error()})
		return
	}
	usage, _ := s.app.AssetUsage(ctx)
	view := mediaView{MaxUpload: s.cfg.MaxUploadBytes}
	for _, a := range assets {
		view.Rows = append(view.Rows, mediaRow{Asset: a, Uses: usage[a.ID]})
		view.TotalBytes += a.Size
	}
	if health := s.app.ObservedState(ctx).Health; len(health.Disks) > 0 {
		view.Disk = &health.Disks[0]
	}
	s.render(w, r, "media", pageData{Title: "Media", Section: "media", Data: view})
}

func (s *Server) handleAdminMediaUpload(w http.ResponseWriter, r *http.Request) {
	res, err := s.ingestUpload(w, r)
	if err != nil {
		redirectWith(w, r, "/admin/media", "", err)
		return
	}
	notice := fmt.Sprintf("Added %s (%s).", res.Asset.Name, formatBytes(res.Asset.Size))
	if res.Duplicate {
		notice = fmt.Sprintf("%s is already in the library; the existing copy was kept.", res.Asset.Name)
	}
	redirectWith(w, r, "/admin/media", notice, nil)
}

func (s *Server) handleAdminMediaDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.app.DeleteMedia(r.Context(), id)
	redirectWith(w, r, "/admin/media", "Media removed.", err)
}

// --- programs ---------------------------------------------------------------

type programRow struct {
	Program  protocol.Program
	IsActive bool
	Problems []string
}

type programsView struct {
	Rows          []programRow
	ActiveProgram string
}

func (s *Server) handleAdminPrograms(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	programs, err := s.app.Programs(ctx)
	if err != nil {
		s.render(w, r, "programs", pageData{Title: "Programs", Section: "programs", Error: err.Error()})
		return
	}
	view := programsView{}
	if active := s.app.ActiveRevision(); active != nil {
		view.ActiveProgram = active.Program.ID
	}
	for _, p := range programs {
		row := programRow{Program: p, IsActive: p.ID == view.ActiveProgram}
		// Surfacing unplayable programs here is the difference between an
		// operator discovering a problem now and discovering it when the
		// gallery opens.
		if err := s.app.ValidateProgram(ctx, p); err != nil {
			var verr *program.ValidationError
			if errors.As(err, &verr) {
				row.Problems = verr.Problems
			} else {
				row.Problems = []string{err.Error()}
			}
		}
		view.Rows = append(view.Rows, row)
	}
	s.render(w, r, "programs", pageData{Title: "Programs", Section: "programs", Data: view})
}

type programEditView struct {
	Program  protocol.Program
	Assets   []protocol.Asset
	IsNew    bool
	IsActive bool
	Problems []string
}

func (s *Server) handleAdminProgramNew(w http.ResponseWriter, r *http.Request) {
	assets, err := s.app.Assets(r.Context())
	if err != nil {
		s.log.Error("could not list media", "error", err)
	}
	s.render(w, r, "program_edit", pageData{
		Title:   "New program",
		Section: "programs",
		Data: programEditView{
			Program: protocol.Program{Loop: true, Items: []protocol.ProgramItem{{}}},
			Assets:  assets,
			IsNew:   true,
		},
	})
}

func (s *Server) handleAdminProgramEdit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, err := s.app.Program(ctx, r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	assets, _ := s.app.Assets(ctx)
	view := programEditView{Program: p, Assets: assets}
	if active := s.app.ActiveRevision(); active != nil {
		view.IsActive = active.Program.ID == p.ID
	}
	if err := s.app.ValidateProgram(ctx, p); err != nil {
		var verr *program.ValidationError
		if errors.As(err, &verr) {
			view.Problems = verr.Problems
		} else {
			view.Problems = []string{err.Error()}
		}
	}
	s.render(w, r, "program_edit", pageData{Title: p.Name, Section: "programs", Data: view})
}

// handleAdminProgramSave accepts the program editor form. The form posts a
// parallel set of item_media/item_duration fields; empty media slots are
// dropped so an operator can leave spare rows blank.
func (s *Server) handleAdminProgramSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		redirectWith(w, r, "/admin/programs", "", err)
		return
	}
	p, err := programFromForm(r)
	if err != nil {
		redirectWith(w, r, programEditURL(r.FormValue("id")), "", err)
		return
	}

	saved, err := s.app.SaveProgram(r.Context(), p)
	if err != nil {
		redirectWith(w, r, programEditURL(p.ID), "", err)
		return
	}
	notice := fmt.Sprintf("Saved %q.", saved.Name)

	if r.FormValue("activate") != "" {
		if _, err := s.app.ActivateProgram(r.Context(), saved.ID); err != nil {
			redirectWith(w, r, programEditURL(saved.ID), "", fmt.Errorf("saved, but could not start playing: %w", err))
			return
		}
		notice = fmt.Sprintf("Saved %q and put it on the display.", saved.Name)
	}
	redirectWith(w, r, "/admin/programs/"+saved.ID, notice, nil)
}

func programEditURL(id string) string {
	if id == "" {
		return "/admin/programs/new"
	}
	return "/admin/programs/" + id
}

func programFromForm(r *http.Request) (protocol.Program, error) {
	p := protocol.Program{
		ID:              strings.TrimSpace(r.FormValue("id")),
		Name:            strings.TrimSpace(r.FormValue("name")),
		Loop:            r.FormValue("loop") != "",
		OperatorVisible: r.FormValue("operator_visible") != "",
	}
	if p.Name == "" {
		return p, errors.New("give the program a name")
	}
	if p.ID == "" {
		p.ID = ids.New("prog")
	}

	mediaIDs := r.Form["item_media"]
	durations := r.Form["item_duration"]
	labels := r.Form["item_label"]
	for i, mediaID := range mediaIDs {
		mediaID = strings.TrimSpace(mediaID)
		if mediaID == "" {
			continue // an empty slot the operator left blank
		}
		kind, _, ok := kindOfSelection(mediaID)
		if !ok {
			return p, fmt.Errorf("item %d: unrecognised media selection", i+1)
		}
		item := protocol.ProgramItem{Kind: kind, MediaID: mediaIDValue(mediaID)}
		if i < len(labels) {
			item.Label = strings.TrimSpace(labels[i])
		}
		if i < len(durations) {
			if secs, err := strconv.Atoi(strings.TrimSpace(durations[i])); err == nil && secs > 0 {
				item.DurationSeconds = secs
			}
		}
		p.Items = append(p.Items, item)
	}
	if len(p.Items) == 0 {
		return p, errors.New("add at least one item to the program")
	}
	return p, nil
}

// The item select carries "<kind>:<media id>" so the form does not need a
// second round trip to learn whether a chosen asset is a video or an image.
func kindOfSelection(value string) (protocol.MediaKind, string, bool) {
	prefix, id, ok := strings.Cut(value, ":")
	if !ok {
		return "", "", false
	}
	kind := protocol.MediaKind(prefix)
	if !kind.Valid() || id == "" {
		return "", "", false
	}
	return kind, id, true
}

func mediaIDValue(value string) string {
	_, id, _ := strings.Cut(value, ":")
	return id
}

func (s *Server) handleAdminProgramDelete(w http.ResponseWriter, r *http.Request) {
	err := s.app.DeleteProgram(r.Context(), r.PathValue("id"))
	redirectWith(w, r, "/admin/programs", "Program deleted.", err)
}

func (s *Server) handleAdminProgramActivate(w http.ResponseWriter, r *http.Request) {
	rev, err := s.app.ActivateProgram(r.Context(), r.PathValue("id"))
	if err != nil {
		redirectWith(w, r, "/admin/programs", "", err)
		return
	}
	redirectWith(w, r, "/admin/programs",
		fmt.Sprintf("%q is now on the display (revision %d).", rev.Program.Name, rev.Revision), nil)
}

// --- playback, system, maintenance -----------------------------------------

func (s *Server) handleAdminPlayback(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	err := s.playbackAction(r, action)
	redirectWith(w, r, returnTo(r, "/admin"), playbackNotice(action), err)
}

func playbackNotice(action string) string {
	switch action {
	case "play":
		return "Playback started."
	case "stop":
		return "Playback stopped."
	case "pause":
		return "Playback paused."
	case "resume":
		return "Playback resumed."
	case "restart":
		return "Program restarted from the beginning."
	case "next":
		return "Skipped to the next item."
	case "previous":
		return "Went back to the previous item."
	default:
		return "Done."
	}
}

func (s *Server) handleAdminSystem(w http.ResponseWriter, r *http.Request) {
	message, err := s.systemAction(r, r.PathValue("action"))
	if err != nil {
		redirectWith(w, r, "/admin/diagnostics", "", err)
		return
	}
	redirectWith(w, r, "/admin/diagnostics", strings.ToUpper(message[:1])+message[1:]+".", nil)
}

func (s *Server) handleAdminMaintenance(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	switch action := r.PathValue("action"); action {
	case "collect-garbage":
		removed, freed, err := s.app.CollectGarbage(ctx)
		notice := "No unused media files were found."
		if removed > 0 {
			notice = fmt.Sprintf("Removed %d unused file(s), freeing %s.", removed, formatBytes(freed))
		}
		redirectWith(w, r, "/admin/diagnostics", notice, err)
	case "verify":
		problems, err := s.app.VerifyLibrary(ctx)
		if err != nil {
			redirectWith(w, r, "/admin/diagnostics", "", err)
			return
		}
		if len(problems) > 0 {
			redirectWith(w, r, "/admin/diagnostics", "",
				fmt.Errorf("media verification found %d problem(s): %s", len(problems), strings.Join(problems, "; ")))
			return
		}
		redirectWith(w, r, "/admin/diagnostics", "Every media file matches its checksum.", nil)
	default:
		redirectWith(w, r, "/admin/diagnostics", "", fmt.Errorf("unknown maintenance action %q", action))
	}
}

// returnTo lets a form say which page to come back to, defaulting safely.
// Only same-site paths are honoured so the parameter cannot be used to bounce
// a staff member to another host.
func returnTo(r *http.Request, fallback string) string {
	target := r.FormValue("return_to")
	if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
		return target
	}
	return fallback
}

// --- diagnostics ------------------------------------------------------------

type diagnosticsView struct {
	State  protocol.ObservedState
	Build  protocol.BuildInfo
	Caps   system.Capabilities
	Paths  map[string]string
	Config diagnosticsConfig
}

// diagnosticsConfig is the subset of configuration that is safe and useful to
// display. Secrets are never included.
type diagnosticsConfig struct {
	Engine              string
	MPVPath             string
	MPVArgs             string
	AutoStart           bool
	DefaultImageSeconds int
	Listen              string
	ControllerURL       string
	AdminAuth           string
}

func (s *Server) handleAdminDiagnostics(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	paths := cfg.Paths()
	adminAuth := "password required"
	if cfg.HTTP.AdminPasswordHash == "" {
		adminAuth = "OPEN — no password configured (development mode)"
	}
	controller := cfg.Controller.URL
	if controller == "" {
		controller = "not configured"
	}
	s.render(w, r, "diagnostics", pageData{
		Title:   "Diagnostics",
		Section: "diagnostics",
		Data: diagnosticsView{
			State: s.app.ObservedState(r.Context()),
			Build: version.Info(),
			Caps:  s.app.System().Capabilities(),
			Paths: map[string]string{
				"Data":       paths.Data,
				"Media":      paths.Media,
				"Active":     paths.Active,
				"Staging":    paths.Staging,
				"State":      paths.State,
				"Runtime":    paths.Runtime,
				"Database":   paths.DatabaseFile(),
				"mpv socket": paths.MPVSocket(),
			},
			Config: diagnosticsConfig{
				Engine:              cfg.Playback.Engine,
				MPVPath:             cfg.Playback.MPVPath,
				MPVArgs:             strings.Join(cfg.Playback.MPVArgs, " "),
				AutoStart:           cfg.Playback.AutoStart,
				DefaultImageSeconds: cfg.Playback.DefaultImageDurationSeconds,
				Listen:              cfg.HTTP.Listen,
				ControllerURL:       controller,
				AdminAuth:           adminAuth,
			},
		},
	})
}
