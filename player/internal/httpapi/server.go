// Package httpapi serves the player's three local interfaces from one
// process: the restricted Simple Mode UI, the full Admin UI, and the JSON
// local API that both of them (and, later, diagnostics tooling) use.
//
// The three are separated by route tree and by privilege, not by process:
//
//	/            -> Simple Mode          no credential, routine operations only
//	/admin/...   -> Admin UI             requires the admin credential
//	/api/v1/...  -> local API            reads and operator actions are open,
//	                                     everything destructive requires admin
//
// That split is what SPEC §9 requires: Simple Mode never exposes a control
// that can destroy media, change system state, or reboot the device.
package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/phs/phs-signage/player/internal/app"
	"github.com/phs/phs-signage/player/internal/auth"
	"github.com/phs/phs-signage/player/internal/config"
)

// Server is the player's HTTP front end.
type Server struct {
	app  *app.App
	cfg  config.HTTPConfig
	log  *slog.Logger
	mux  *http.ServeMux
	tmpl *templates
}

// NewServer builds the HTTP handler for a player.
func NewServer(a *app.App, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.Default()
	}
	tmpl, err := loadTemplates()
	if err != nil {
		return nil, err
	}
	s := &Server{
		app:  a,
		cfg:  a.Config().HTTP,
		log:  log.With("component", "http"),
		mux:  http.NewServeMux(),
		tmpl: tmpl,
	}
	s.routes()
	return s, nil
}

// Handler returns the root handler with logging and safety middleware applied.
func (s *Server) Handler() http.Handler {
	return s.withRecovery(s.withRequestLog(s.mux))
}

// ListenAndServe runs the server until ctx is cancelled, then shuts it down
// gracefully.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr:    addr,
		Handler: s.Handler(),
		// Uploads of multi-gigabyte videos over a slow LAN must not be cut
		// off, so there is no global write timeout; the read header timeout
		// still protects against a stalled client holding a connection.
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.log.Info("local interfaces listening",
		"address", ln.Addr().String(),
		"simple", "http://"+hostHint(ln.Addr().String())+"/",
		"admin", "http://"+hostHint(ln.Addr().String())+"/admin")

	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
		return <-errCh
	}
}

func hostHint(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "<player-address>"
	}
	return net.JoinHostPort(host, port)
}

// --- middleware -------------------------------------------------------------

// requireAdmin gates a handler behind the admin credential (SPEC §9).
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AdminPasswordHash == "" {
			if s.cfg.AllowUnauthenticatedAdmin {
				next(w, r)
				return
			}
			// Fail closed: a configuration mistake must not silently open
			// the destructive routes.
			http.Error(w, "Admin access is not configured on this player.", http.StatusServiceUnavailable)
			return
		}
		user, password, ok := r.BasicAuth()
		userOK := subtle.ConstantTimeCompare([]byte(user), []byte(s.cfg.AdminUser)) == 1
		if !ok || !userOK || !auth.Verify(s.cfg.AdminPasswordHash, password) {
			s.log.Warn("admin authentication failed", "remote", clientIP(r), "path", r.URL.Path)
			w.Header().Set("WWW-Authenticate", `Basic realm="PHS Player Admin", charset="UTF-8"`)
			http.Error(w, "Administrator credentials are required.", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// isAdmin reports whether the request carries valid admin credentials,
// without challenging for them. Used to decide how much a shared page shows.
func (s *Server) isAdmin(r *http.Request) bool {
	if s.cfg.AdminPasswordHash == "" {
		return s.cfg.AllowUnauthenticatedAdmin
	}
	user, password, ok := r.BasicAuth()
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(user), []byte(s.cfg.AdminUser)) == 1 &&
		auth.Verify(s.cfg.AdminPasswordHash, password)
}

// sameOrigin rejects cross-site state-changing requests. On a trusted LAN the
// realistic attack is a staff member's browser being pointed at a hostile page
// that submits a form to the player, and this closes that off without needing
// sessions or tokens.
func (s *Server) sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Browsers that send Sec-Fetch-Site give an unambiguous answer.
		switch r.Header.Get("Sec-Fetch-Site") {
		case "same-origin", "none", "":
		default:
			http.Error(w, "Cross-site requests are not allowed.", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if !strings.EqualFold(stripScheme(origin), r.Host) {
				http.Error(w, "Cross-site requests are not allowed.", http.StatusForbidden)
				return
			}
		}
		next(w, r)
	}
}

func stripScheme(origin string) string {
	if _, rest, ok := strings.Cut(origin, "://"); ok {
		return rest
	}
	return origin
}

func (s *Server) withRequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// Status polling is frequent and uninteresting; log it at debug.
		level := slog.LevelInfo
		if r.Method == http.MethodGet {
			level = slog.LevelDebug
		}
		s.log.Log(r.Context(), level, "request",
			"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"duration", time.Since(start).Round(time.Millisecond), "remote", clientIP(r))
	})
}

func (s *Server) withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				// A panic in a handler must never take down a player that is
				// happily showing video.
				s.log.Error("panic while handling request", "path", r.URL.Path, "panic", rec)
				http.Error(w, "The player encountered an internal error.", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
