package runtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Transfer only this disposable test's settings over stdin. The command line
// and child environment never contain an OIDC session or a client secret.
type crashDecision struct {
	Schema, Path, Session, Secret string
	Login                         OperationsOIDC
	Certificate                   []byte
}

type stalledReply struct{ *httptest.ResponseRecorder }

func (w stalledReply) Write(body []byte) (int, error) {
	if w.Code == http.StatusOK && bytes.Contains(body, []byte(`"state":"replayed"`)) {
		// The actual handler reached its success response. Stop before writing
		// any bytes to a client. Only the test process has this barrier.
		_, _ = fmt.Fprintln(os.Stdout, "replay-before-response")
		select {}
	}
	return w.ResponseRecorder.Write(body)
}

func TestOIDCCrashChild(t *testing.T) {
	if os.Getenv("PF_TEST_CRASH_OPERATOR") != "1" {
		t.Skip("run TestOIDCReplayAPIDeath")
	}
	var decision crashDecision
	require.NoError(t, json.NewDecoder(os.Stdin).Decode(&decision))
	cert, err := x509.ParseCertificate(decision.Certificate)
	require.NoError(t, err)
	decision.Login.RootCAs = x509.NewCertPool()
	decision.Login.RootCAs.AddCert(cert)
	decision.Login.ClientSecret = decision.Secret
	web, _ := (&operationsLab{schema: decision.Schema}).start(t, decision.Login, false)
	session := &http.Cookie{Name: operatorSessionCookie, Value: decision.Session}
	web.ServeHTTP(stalledReply{httptest.NewRecorder()}, consoleRequest("POST", decision.Path, session, "fault-fixed"))
	t.Fatal("did not reach the replay barrier")
}

func killBeforeReply(t *testing.T, decision crashDecision) {
	t.Helper()
	bin, err := os.Executable()
	require.NoError(t, err)
	input, err := json.Marshal(decision)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// #nosec G204 -- launch only the current Go test executable.
	child := exec.CommandContext(ctx, bin, "-test.run=^TestOIDCCrashChild$")
	child.Env = append(os.Environ(), "PF_TEST_CRASH_OPERATOR=1")
	child.Stdin = bytes.NewReader(input)
	out, err := child.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		if scanner.Text() == "replay-before-response" {
			err = child.Process.Kill()
			waitErr := child.Wait()
			require.NoError(t, err)
			require.Error(t, waitErr)
			return
		}
	}
	_ = child.Wait()
	t.Fatal("API did not reach its post-commit response barrier")
}

func TestOIDCReplayAPIDeath(t *testing.T) {
	l := newOperationsLab(t)
	cfg := l.issuer.config()
	a, stop := l.start(t, cfg, false)
	l.seed(t)
	session := l.login(t, a, a, "riley")
	var page struct{ Items []reviewedDelivery }
	resp := serveConsole(a, consoleRequest("GET", "/api/dlq?topic=orders", session, ""))
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	stop()
	row := page.Items[0]
	path := fmt.Sprintf("/api/dlq/%d/replay?topic=orders&revision=%s", row.ID, row.Revision)
	killBeforeReply(t, crashDecision{
		Schema: l.schema, Path: path, Session: session.Value, Secret: cfg.ClientSecret, Login: cfg, Certificate: l.issuer.server.Certificate().Raw,
	})
	replacement, _ := l.start(t, cfg, false)
	history := serveConsole(replacement, consoleRequest("GET", "/api/audit?topic=orders", session, ""))
	require.Equal(t, 200, history.Code)
	for _, part := range []string{`"result":"replayed"`, `"reason":"fault-fixed"`, `"actor":"riley"`, row.Revision} {
		require.Contains(t, history.Body.String(), part)
	}
	require.Equal(t, 404, serveConsole(replacement, consoleRequest("POST", path, session, "duplicate-checked")).Code)
	var moved, committed int
	require.NoError(t, l.db.QueryRow("SELECT count(*) FROM "+l.prefix+".messages WHERE uuid='order-one'").Scan(&moved))
	require.NoError(t, l.db.QueryRow("SELECT count(*) FROM "+l.prefix+".operations_audit WHERE result='replayed'").Scan(&committed))
	require.Equal(t, 1, moved)
	require.Equal(t, 1, committed)
}
