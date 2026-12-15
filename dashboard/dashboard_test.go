package dashboard_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/drblury/protoflow/dashboard"
)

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
