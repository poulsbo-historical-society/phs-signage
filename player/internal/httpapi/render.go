package httpapi

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// staticHandler serves the embedded CSS and JS. Assets are embedded in the
// binary (SPEC §4A.4) so a player installation is one file plus its data
// directory.
func staticHandler() http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic("httpapi: static assets are missing from the binary: " + err.Error())
	}
	return http.FileServer(http.FS(sub))
}

// templates holds the parsed page templates. Each page is parsed together
// with layout.html so a page can override blocks in the shared chrome.
type templates struct {
	pages map[string]*template.Template
}

var templateFuncs = template.FuncMap{
	"bytes":      formatBytes,
	"celsius":    formatCelsius,
	"duration":   formatDuration,
	"timeAgo":    formatTimeAgo,
	"localTime":  formatLocalTime,
	"percent":    func(f float64) string { return fmt.Sprintf("%.0f%%", f) },
	"stateLabel": stateLabel,
	"stateClass": stateClass,
	"kindLabel":  kindLabel,
	"add":        func(a, b int) int { return a + b },
	// spare yields n blank slots so the program editor can offer extra rows
	// without any client-side scripting.
	"spare": func(n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	},
	"join": strings.Join,
}

func loadTemplates() (*templates, error) {
	entries, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	t := &templates{pages: map[string]*template.Template{}}
	for _, entry := range entries {
		name := strings.TrimSuffix(strings.TrimPrefix(entry, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		tmpl, err := template.New("layout.html").Funcs(templateFuncs).
			ParseFS(templateFS, "templates/layout.html", entry)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", entry, err)
		}
		t.pages[name] = tmpl
	}
	if len(t.pages) == 0 {
		return nil, fmt.Errorf("no page templates were embedded")
	}
	return t, nil
}

// pageData is the common shape every page receives.
type pageData struct {
	Title      string
	PlayerName string
	PlayerID   string
	Section    string
	Notice     string
	Error      string
	IsAdmin    bool
	Version    string
	Data       any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, page string, data pageData) {
	tmpl, ok := s.tmpl.pages[page]
	if !ok {
		s.log.Error("template not found", "page", page)
		http.Error(w, "The player could not render this page.", http.StatusInternalServerError)
		return
	}
	cfg := s.app.Config()
	data.PlayerName = cfg.PlayerName
	data.PlayerID = cfg.PlayerID
	data.IsAdmin = s.isAdmin(r)
	if data.Notice == "" {
		data.Notice = r.URL.Query().Get("notice")
	}
	if data.Error == "" {
		data.Error = r.URL.Query().Get("error")
	}

	// Render to a buffer first: a template error halfway through would
	// otherwise emit a half-written page with a 200 status.
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		s.log.Error("template execution failed", "page", page, "error", err)
		http.Error(w, "The player could not render this page.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	buf.WriteTo(w)
}

// redirectWith implements the post/redirect/get pattern used by every form,
// carrying the outcome in the query string so a refresh cannot resubmit.
func redirectWith(w http.ResponseWriter, r *http.Request, path, notice string, err error) {
	q := url.Values{}
	if err != nil {
		q.Set("error", err.Error())
	} else if notice != "" {
		q.Set("notice", notice)
	}
	target := path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// --- template helpers -------------------------------------------------------

// formatBytes accepts the signed sizes used for media and the unsigned ones
// reported by statfs, so templates do not have to convert.
func formatBytes(value any) string {
	var n int64
	switch v := value.(type) {
	case int64:
		n = v
	case int:
		n = int64(v)
	case uint64:
		n = int64(v)
	default:
		return "—"
	}
	const unit = 1024
	if n < 0 {
		return "—"
	}
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func formatCelsius(t *float64) string {
	if t == nil {
		return "—"
	}
	return fmt.Sprintf("%.0f°C", *t)
}

func formatDuration(seconds int64) string {
	if seconds <= 0 {
		return "—"
	}
	d := time.Duration(seconds) * time.Second
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
}

func formatTimeAgo(rfc3339 string) string {
	if rfc3339 == "" {
		return "never"
	}
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return rfc3339
	}
	elapsed := time.Since(t)
	if elapsed < time.Minute {
		return "just now"
	}
	return formatDuration(int64(elapsed.Seconds())) + " ago"
}

func formatLocalTime(rfc3339 string) string {
	if rfc3339 == "" {
		return "—"
	}
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return rfc3339
	}
	return t.Local().Format("2 Jan 2006, 15:04")
}

func stateLabel(state protocol.PlaybackState) string {
	switch state {
	case protocol.PlaybackPlaying:
		return "Playing"
	case protocol.PlaybackPaused:
		return "Paused"
	case protocol.PlaybackStopped:
		return "Stopped"
	case protocol.PlaybackError:
		return "Problem"
	default:
		return string(state)
	}
}

func stateClass(state protocol.PlaybackState) string {
	switch state {
	case protocol.PlaybackPlaying:
		return "ok"
	case protocol.PlaybackPaused:
		return "warn"
	case protocol.PlaybackError:
		return "bad"
	default:
		return "idle"
	}
}

func kindLabel(kind protocol.MediaKind) string {
	switch kind {
	case protocol.KindVideo:
		return "Video"
	case protocol.KindImage:
		return "Image"
	default:
		return string(kind)
	}
}
