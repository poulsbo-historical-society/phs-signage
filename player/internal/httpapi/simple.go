package httpapi

import (
	"net/http"

	"github.com/phs/phs-signage/shared/protocol"
)

// simpleView drives the restricted operator interface (P-007).
//
// It shows what is on the display, the programs an administrator has
// approved, and three routine controls. There is deliberately nothing here
// that can delete media, edit a program, restart the service or reboot the
// device: those live behind the Admin credential.
type simpleView struct {
	Playback protocol.PlaybackStatus
	Programs []protocol.Program
	Current  string
	// Healthy is false when something needs an administrator's attention;
	// Simple Mode says so plainly rather than showing diagnostics.
	Healthy bool
}

func (s *Server) handleSimple(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := s.app.ObservedState(ctx)
	programs, err := s.app.OperatorPrograms(ctx)
	if err != nil {
		s.log.Error("could not list operator programs", "error", err)
	}
	view := simpleView{
		Playback: state.Playback,
		Programs: programs,
		Healthy:  state.Health.Level != protocol.HealthError,
	}
	if active := s.app.ActiveRevision(); active != nil {
		view.Current = active.Program.ID
	}
	s.render(w, r, "simple", pageData{Title: "Display", Section: "simple", Data: view})
}

func (s *Server) handleSimpleSetProgram(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		redirectWith(w, r, "/simple", "", err)
		return
	}
	rev, err := s.activateForOperator(r, r.FormValue("program_id"))
	if err != nil {
		redirectWith(w, r, "/simple", "", err)
		return
	}
	redirectWith(w, r, "/simple", "Now showing "+rev.Program.Name+".", nil)
}

func (s *Server) handleSimpleRestart(w http.ResponseWriter, r *http.Request) {
	err := s.app.RestartProgram(r.Context())
	redirectWith(w, r, "/simple", "Started the program again from the beginning.", err)
}

func (s *Server) handleSimplePause(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		redirectWith(w, r, "/simple", "", err)
		return
	}
	paused := r.FormValue("paused") == "true"
	if err := s.app.Pause(r.Context(), paused); err != nil {
		redirectWith(w, r, "/simple", "", err)
		return
	}
	notice := "Playback resumed."
	if paused {
		notice = "Playback paused."
	}
	redirectWith(w, r, "/simple", notice, nil)
}
