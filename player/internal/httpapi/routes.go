package httpapi

import (
	"net/http"
)

// routes registers every endpoint. The grouping mirrors the privilege split
// described in the package comment; anything that mutates state also passes
// through sameOrigin.
func (s *Server) routes() {
	post := func(pattern string, h http.HandlerFunc) {
		s.mux.HandleFunc("POST "+pattern, s.sameOrigin(h))
	}
	adminPost := func(pattern string, h http.HandlerFunc) {
		s.mux.HandleFunc("POST "+pattern, s.sameOrigin(s.requireAdmin(h)))
	}
	adminGet := func(pattern string, h http.HandlerFunc) {
		s.mux.HandleFunc("GET "+pattern, s.requireAdmin(h))
	}

	// --- Simple Mode (P-007): routine museum operations only ---
	s.mux.HandleFunc("GET /{$}", s.handleRoot)
	s.mux.HandleFunc("GET /simple", s.handleSimple)
	post("/simple/program", s.handleSimpleSetProgram)
	post("/simple/restart", s.handleSimpleRestart)
	post("/simple/pause", s.handleSimplePause)

	// --- Admin UI (P-006) ---
	adminGet("/admin", s.handleAdminDashboard)
	adminGet("/admin/media", s.handleAdminMedia)
	adminGet("/admin/programs", s.handleAdminPrograms)
	adminGet("/admin/programs/new", s.handleAdminProgramNew)
	adminGet("/admin/programs/{id}", s.handleAdminProgramEdit)
	adminGet("/admin/diagnostics", s.handleAdminDiagnostics)

	adminPost("/admin/media/upload", s.handleAdminMediaUpload)
	adminPost("/admin/media/{id}/delete", s.handleAdminMediaDelete)
	adminPost("/admin/programs/save", s.handleAdminProgramSave)
	adminPost("/admin/programs/{id}/delete", s.handleAdminProgramDelete)
	adminPost("/admin/programs/{id}/activate", s.handleAdminProgramActivate)
	adminPost("/admin/playback/{action}", s.handleAdminPlayback)
	adminPost("/admin/system/{action}", s.handleAdminSystem)
	adminPost("/admin/maintenance/{action}", s.handleAdminMaintenance)

	// --- local API ---
	// Reads are open: they are what the UIs poll, and they expose nothing an
	// operator standing at the display cannot already see.
	s.mux.HandleFunc("GET /api/v1/status", s.apiStatus)
	s.mux.HandleFunc("GET /api/v1/health", s.apiHealth)
	s.mux.HandleFunc("GET /api/v1/playback", s.apiPlayback)
	s.mux.HandleFunc("GET /api/v1/programs", s.apiPrograms)
	s.mux.HandleFunc("GET /api/v1/programs/{id}", s.apiProgram)
	s.mux.HandleFunc("GET /api/v1/version", s.apiVersion)

	// Operator actions: non-destructive, the API equivalent of Simple Mode.
	post("/api/v1/operator/program", s.apiOperatorSetProgram)
	post("/api/v1/operator/restart", s.apiOperatorRestart)
	post("/api/v1/operator/pause", s.apiOperatorPause)

	// Everything below changes media, programs or the host.
	adminGet("/api/v1/media", s.apiMedia)
	s.mux.HandleFunc("GET /api/v1/media/{id}/content", s.requireAdmin(s.apiMediaContent))
	adminPost("/api/v1/media", s.apiMediaUpload)
	s.mux.HandleFunc("DELETE /api/v1/media/{id}", s.sameOrigin(s.requireAdmin(s.apiMediaDelete)))
	adminPost("/api/v1/programs", s.apiProgramSave)
	s.mux.HandleFunc("DELETE /api/v1/programs/{id}", s.sameOrigin(s.requireAdmin(s.apiProgramDelete)))
	adminPost("/api/v1/programs/{id}/activate", s.apiProgramActivate)
	adminPost("/api/v1/playback/{action}", s.apiPlaybackAction)
	adminPost("/api/v1/system/{action}", s.apiSystemAction)
	adminPost("/api/v1/maintenance/{action}", s.apiMaintenanceAction)

	// --- infrastructure ---
	// healthz answers as long as the HTTP server is alive; systemd and any
	// external monitor use it as a liveness probe, so it must not depend on
	// playback being healthy.
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
	})
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler()))
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/simple", http.StatusFound)
}
