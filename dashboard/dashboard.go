// Package dashboard embeds a self-contained operator console for a Protoflow
// service. It makes same-origin requests to the running service's web APIs.
// Register it through ServiceDependencies.Dashboard with WebUIEnabled enabled.
package dashboard

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

//go:embed index.html
var page string

//go:embed dashboard.css
var stylesheet string

//go:embed dashboard.js
var script string

// Handler serves the embedded dashboard without a custom service label.
func Handler() http.Handler { return ForService("Service") }

// ForService returns a dashboard labeled with the provided service name.
// The page contains no connection strings, credentials or message contents.
// Serve it at the root of the same origin as /api/handlers.
func ForService(name string) http.Handler {
	return WithGuide(name, Guide{})
}

// Guide provides brief service-specific instructions to a new dashboard user.
// All text is public before sign-in. Use variable names, never secret values,
// private file paths, access links or sensitive business data.
type Guide struct {
	FirstMessage string // how to generate a first observation
	ReadAccess   string // where to find read credentials
	ReplayAccess string // what a replay operator needs for this service
	ExtraLink    Link   // optional same-origin tool shown after a successful operations read
}

// Link points to a public page shell on the same origin. Authenticate every
// request for data on that page independently. Credentials never cross links.
type Link struct {
	Path string // root-relative path without a query, fragment or escaped segments
	Name string // short public label
}

var pagePath = regexp.MustCompile(`^/[A-Za-z0-9][A-Za-z0-9_-]*(/[A-Za-z0-9][A-Za-z0-9_-]*)*$`)

func (l Link) markup() string {
	if len(l.Path) > 256 || !pagePath.MatchString(l.Path) || len(l.Name) > 64 || strings.TrimSpace(l.Name) == "" {
		return ""
	}
	return `<a id="extraLink" href="` + l.Path + `" hidden>` + html.EscapeString(l.Name) + ` →</a>`
}

// WithGuide is ForService with application-specific onboarding. Empty fields
// get generic instructions. The guide changes copy only, never permissions.
func WithGuide(name string, guide Guide) http.Handler {
	if strings.TrimSpace(name) == "" {
		name = "Service"
	}
	text := func(value, fallback string) string {
		if strings.TrimSpace(value) == "" {
			return fallback
		}
		return html.EscapeString(value)
	}
	body := strings.NewReplacer(
		"@@name@@", html.EscapeString(name),
		"@@link@@", guide.ExtraLink.markup(),
		"@@first@@", text(guide.FirstMessage, "Publish a message to an input topic shown in Overview. Watch the handler count change when it runs."),
		"@@read@@", text(guide.ReadAccess, "Ask the service owner for an operations read token. A read token lets you inspect activity without replaying messages."),
		"@@replay@@", text(guide.ReplayAccess, "To replay a failed delivery, ask the service owner for operator access. A read token cannot move messages."),
		"@@css@@", stylesheet, "@@js@@", script,
	).Replace(page)
	policy := "default-src 'none'; script-src " + digest(script) + "; style-src " + digest(stylesheet) + "; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, body)
		}
	})
}

func digest(data string) string {
	// HTML parsers normalize CRLF, including files checked out on Windows.
	sum := sha256.Sum256([]byte(strings.ReplaceAll(data, "\r\n", "\n")))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}
