package dashboard_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/drblury/protoflow/dashboard"
)

func TestGuideOnlyChangesPublicInstructions(t *testing.T) {
	guide := dashboard.Guide{
		FirstMessage: "Post to /repairs & check the audit handler.",
		ReadAccess:   "Use READ_KEY from <local settings>.",
		ReplayAccess: "Contact </p><script>owner()</script> @@js@@",
	}
	page := func(g dashboard.Guide) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		dashboard.WithGuide("Repair desk", g).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w
	}
	base, custom := page(dashboard.Guide{}), page(guide)
	if base.Header().Get("Content-Security-Policy") != custom.Header().Get("Content-Security-Policy") {
		t.Fatal("guide text changed the script or style")
	}
	body := custom.Body.String()
	if strings.Count(body, "<script>") != 1 || !strings.Contains(body, "/repairs &amp; check") ||
		!strings.Contains(body, "READ_KEY from &lt;local settings&gt;") ||
		!strings.Contains(body, "&lt;/script&gt; @@js@@") {
		t.Fatal("the guide must be literal, escaped text")
	}
	if strings.Contains(base.Body.String(), "@@") || !strings.Contains(base.Body.String(), "operations read token") {
		t.Fatal("missing default guide")
	}
}

func TestDashboard(t *testing.T) {
	handler := dashboard.ForService(`</title><script>alert("bad")</script>@@js@@`)
	call := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	response := call("GET", "/")
	body := response.Body.String()
	if response.Code != http.StatusOK || strings.Contains(body, "</title><script>") || !strings.Contains(body, "&lt;/title&gt;") || strings.Count(body, "<script>") != 1 {
		t.Fatal("expected a safe, self-contained page")
	}
	policy := response.Header().Get("Content-Security-Policy")
	if strings.Count(policy, "'sha256-") != 2 || !strings.Contains(policy, "connect-src 'self'") || strings.Contains(policy, "unsafe-") {
		t.Fatal("missing content policy")
	}
	if response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(body, "/api/handlers") || !strings.Contains(body, "/api/events") || !strings.Contains(body, "/api/dlq") {
		t.Fatal("missing dashboard APIs")
	}
	head := call(http.MethodHead, "/")
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatal("invalid header response")
	}
	if call("POST", "/").Code != 405 || call("GET", "/not-found").Code != 404 {
		t.Fatal("dashboard must only serve reads of its mount point")
	}
}

func TestGuideLinksAreLocalAndCredentialFree(t *testing.T) {
	render := func(path string) string {
		w := httptest.NewRecorder()
		dashboard.WithGuide("Test", dashboard.Guide{
			ExtraLink: dashboard.Link{Name: `Review <deliveries>`, Path: path},
		}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Body.String()
	}
	if !strings.Contains(render("/deliveries"), `id="extraLink" href="/deliveries" hidden>Review &lt;deliveries&gt;`) {
		t.Fatal("expected a hidden local link with an escaped label")
	}
	for _, invalid := range []string{"", "/", "//example.org", "https://example.org/", "/a/../b", "/a?token=hidden", "/a#secret", "/%2fother", `/a" onclick="bad`, `/\outside`} {
		if strings.Contains(render(invalid), `id="extraLink"`) {
			t.Errorf("allowed unsafe tool link %q", invalid)
		}
	}
}
