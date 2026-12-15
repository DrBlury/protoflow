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
	if strings.TrimSpace(name) == "" {
		name = "Service"
	}
	body := strings.NewReplacer("@@name@@", html.EscapeString(name), "@@css@@", stylesheet, "@@js@@", script).Replace(page)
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
