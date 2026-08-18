package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/phs/phs-signage/player/internal/media"
	"github.com/phs/phs-signage/player/internal/program"
	"github.com/phs/phs-signage/player/internal/store"
	"github.com/phs/phs-signage/player/internal/system"
	"github.com/phs/phs-signage/player/internal/version"
	"github.com/phs/phs-signage/shared/protocol"
)

// apiError is the single error shape every JSON endpoint returns.
type apiError struct {
	Error string `json:"error"`
	// Problems carries the individual reasons a program failed validation, so
	// a caller does not have to parse a sentence.
	Problems []string `json:"problems,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(payload)
}

// writeError maps a domain error onto an HTTP status. Keeping the mapping in
// one place means every endpoint reports the same failure the same way.
func writeError(w http.ResponseWriter, err error) {
	var validation *program.ValidationError
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, apiError{Error: "not found"})
	case errors.As(err, &validation):
		writeJSON(w, http.StatusConflict, apiError{Error: validation.Error(), Problems: validation.Problems})
	case errors.Is(err, media.ErrUnsupportedType):
		writeJSON(w, http.StatusUnsupportedMediaType, apiError{Error: err.Error()})
	case errors.Is(err, system.ErrNotPermitted):
		writeJSON(w, http.StatusForbidden, apiError{Error: err.Error()})
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
	}
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	return nil
}

// --- reads ------------------------------------------------------------------

func (s *Server) apiStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.ObservedState(r.Context()))
}

func (s *Server) apiHealth(w http.ResponseWriter, r *http.Request) {
	state := s.app.ObservedState(r.Context())
	status := http.StatusOK
	if state.Health.Level == protocol.HealthError {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, state.Health)
}

func (s *Server) apiPlayback(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.PlaybackStatus())
}

func (s *Server) apiVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, version.Info())
}

// apiPrograms lists programs. Without admin credentials only the programs
// approved for operators are visible, matching what Simple Mode shows.
func (s *Server) apiPrograms(w http.ResponseWriter, r *http.Request) {
	var (
		programs []protocol.Program
		err      error
	)
	if s.isAdmin(r) {
		programs, err = s.app.Programs(r.Context())
	} else {
		programs, err = s.app.OperatorPrograms(r.Context())
	}
	if err != nil {
		writeError(w, err)
		return
	}
	if programs == nil {
		programs = []protocol.Program{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"programs": programs})
}

func (s *Server) apiProgram(w http.ResponseWriter, r *http.Request) {
	p, err := s.app.Program(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	if !p.OperatorVisible && !s.isAdmin(r) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "not found"})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// --- operator actions -------------------------------------------------------

func (s *Server) apiOperatorSetProgram(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProgramID string `json:"program_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	rev, err := s.activateForOperator(r, req.ProgramID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revision": rev.Revision,
		"program":  rev.Program,
		"playback": s.app.PlaybackStatus(),
	})
}

// activateForOperator enforces the Simple Mode restriction: an operator may
// only switch to a program an administrator has approved (P-007).
func (s *Server) activateForOperator(r *http.Request, programID string) (*program.Revision, error) {
	if strings.TrimSpace(programID) == "" {
		return nil, errors.New("choose a program")
	}
	p, err := s.app.Program(r.Context(), programID)
	if err != nil {
		return nil, err
	}
	if !p.OperatorVisible && !s.isAdmin(r) {
		return nil, fmt.Errorf("program %q is not available for operator selection", p.Name)
	}
	return s.app.ActivateProgram(r.Context(), programID)
}

func (s *Server) apiOperatorRestart(w http.ResponseWriter, r *http.Request) {
	if err := s.app.RestartProgram(r.Context()); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.app.PlaybackStatus())
}

func (s *Server) apiOperatorPause(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := s.app.Pause(r.Context(), req.Paused); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.app.PlaybackStatus())
}

// --- media (admin) ----------------------------------------------------------

func (s *Server) apiMedia(w http.ResponseWriter, r *http.Request) {
	assets, err := s.app.Assets(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	if assets == nil {
		assets = []protocol.Asset{}
	}
	usage, _ := s.app.AssetUsage(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"assets": assets, "usage": usage})
}

func (s *Server) apiMediaUpload(w http.ResponseWriter, r *http.Request) {
	res, err := s.ingestUpload(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusCreated
	if res.Duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"asset": res.Asset, "duplicate": res.Duplicate})
}

// ingestUpload streams a multipart upload straight into the media library.
// Nothing is buffered in memory or in a temporary copy, because a museum
// video can be several gigabytes and a Pi has neither the RAM nor the spare
// SD-card writes.
func (s *Server) ingestUpload(w http.ResponseWriter, r *http.Request) (media.IngestResult, error) {
	var empty media.IngestResult
	contentType := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		return empty, errors.New("upload must be a multipart/form-data request")
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes)

	reader, err := r.MultipartReader()
	if err != nil {
		return empty, fmt.Errorf("read upload: %w", err)
	}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return empty, errors.New("no file was included in the upload")
		}
		if err != nil {
			return empty, fmt.Errorf("read upload: %w", err)
		}
		if part.FormName() != "file" || part.FileName() == "" {
			part.Close()
			continue
		}
		result, err := s.app.UploadMedia(r.Context(), part.FileName(), part)
		part.Close()
		return result, err
	}
}

func (s *Server) apiMediaDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteMedia(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) apiMediaContent(w http.ResponseWriter, r *http.Request) {
	f, asset, err := s.app.OpenMedia(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", asset.ContentType)
	// ServeContent gives range requests, which is what makes a browser able
	// to scrub a preview video.
	http.ServeContent(w, r, asset.Name, info.ModTime(), f)
}

// --- programs (admin) -------------------------------------------------------

func (s *Server) apiProgramSave(w http.ResponseWriter, r *http.Request) {
	var p protocol.Program
	if err := decodeJSON(r, &p); err != nil {
		writeError(w, err)
		return
	}
	saved, err := s.app.SaveProgram(r.Context(), p)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) apiProgramDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteProgram(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) apiProgramActivate(w http.ResponseWriter, r *http.Request) {
	rev, err := s.app.ActivateProgram(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revision": rev.Revision,
		"program":  rev.Program,
		"playback": s.app.PlaybackStatus(),
	})
}

// --- playback, system, maintenance (admin) ----------------------------------

func (s *Server) apiPlaybackAction(w http.ResponseWriter, r *http.Request) {
	if err := s.playbackAction(r, r.PathValue("action")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.app.PlaybackStatus())
}

func (s *Server) playbackAction(r *http.Request, action string) error {
	ctx := r.Context()
	switch action {
	case "play":
		return s.app.Play(ctx)
	case "stop":
		return s.app.StopPlayback(ctx)
	case "pause":
		return s.app.Pause(ctx, true)
	case "resume":
		return s.app.Pause(ctx, false)
	case "restart":
		return s.app.RestartProgram(ctx)
	case "next":
		return s.app.NextItem(ctx)
	case "previous":
		return s.app.PreviousItem(ctx)
	default:
		return fmt.Errorf("unknown playback action %q", action)
	}
}

func (s *Server) apiSystemAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	message, err := s.systemAction(r, action)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": message})
}

// systemAction performs a privileged host operation. Both restart and reboot
// terminate this process, so the reply is written before the command runs.
func (s *Server) systemAction(r *http.Request, action string) (string, error) {
	switch action {
	case "restart-service":
		s.log.Warn("player service restart requested", "remote", clientIP(r))
		go runDetached(s.app.System().RestartService)
		return "the player service is restarting", nil
	case "reboot":
		if !s.app.System().Capabilities().CanReboot {
			return "", fmt.Errorf("%w: reboot is not available", system.ErrNotPermitted)
		}
		s.log.Warn("device reboot requested", "remote", clientIP(r))
		go runDetached(s.app.System().Reboot)
		return "the device is rebooting", nil
	default:
		return "", fmt.Errorf("unknown system action %q", action)
	}
}

func (s *Server) apiMaintenanceAction(w http.ResponseWriter, r *http.Request) {
	switch action := r.PathValue("action"); action {
	case "collect-garbage":
		removed, freed, err := s.app.CollectGarbage(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "freed_bytes": freed})
	case "verify":
		problems, err := s.app.VerifyLibrary(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		if problems == nil {
			problems = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"problems": problems})
	default:
		writeError(w, fmt.Errorf("unknown maintenance action %q", action))
	}
}

// runDetached performs a host operation that outlives its request. The HTTP
// response has already been written and the request context is about to be
// cancelled, but systemctl still has to run.
func runDetached(op func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	op(ctx)
}
