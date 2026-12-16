package runtime

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Use the actual dashboard, OIDC signing and token flow, and a fresh schema
// for each browser engine. Neither a real identity nor production data is used.
func TestOIDCOperatorBrowser(t *testing.T) {
	engines := os.Getenv("PROTOFLOW_TEST_OPERATOR_BROWSERS")
	if engines == "" {
		t.Skip("opt in after installing tests/dashboard dependencies and Playwright engines")
	}
	require.NotEmpty(t, os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"), "run with scripts/test-brokers.sh")
	for _, engine := range strings.Split(engines, ",") {
		require.Contains(t, []string{"chromium", "firefox", "webkit"}, engine)
		t.Run(engine, func(t *testing.T) { exerciseOperatorBrowser(t, engine) })
	}
}

func exerciseOperatorBrowser(t *testing.T, engine string) {
	t.Helper()
	l := newOperationsLab(t)
	cfg := l.issuer.config()
	console := httptest.NewUnstartedServer(nil)
	t.Cleanup(console.Close)
	// Cross-site by design. The issuer uses 127.0.0.1 and can never receive
	// the host-only cookie for localhost, even though both are loopback.
	cfg.Origin = fmt.Sprintf("https://localhost:%d", console.Listener.Addr().(*net.TCPAddr).Port)
	console.Config.Handler, _ = l.start(t, cfg, false)
	l.seed(t)
	l.seedOperatorHistory(t)
	console.StartTLS()
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	// #nosec G204 -- Fixed local test entry point, allowlisted engine, loopback test servers.
	cmd := exec.CommandContext(ctx, "node", "../../tests/dashboard/signin.js", engine, cfg.Origin, l.issuer.server.URL)
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "PROTOFLOW_TEST_POSTGRES_URL=") && !strings.HasPrefix(item, "PROTOFLOW_TEST_NATS_URL=") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 12 && engine == "webkit" {
		t.Skip("WebKit requires the user's normal home and default keychain")
	}
	require.NoError(t, err, "signed-in dashboard journey\n%s", out)
	var decisions string
	require.NoError(t, l.db.QueryRow("SELECT string_agg(result || '/' || reason, ',' ORDER BY id) FROM "+l.prefix+".operations_audit WHERE actor='riley'").Scan(&decisions))
	require.Equal(t, "held/investigation,released/release-approved,replayed/fault-fixed", decisions)
	var sessions int
	require.NoError(t, l.db.QueryRow("SELECT count(*) FROM "+l.prefix+".operations_sessions").Scan(&sessions))
	require.Zero(t, sessions)
}

func (l *operationsLab) seedOperatorHistory(t *testing.T) {
	t.Helper()
	// Fill a second page and add a read-only interruption. An unauthorized
	// actor, another service and the ungranted stock topic must stay invisible.
	_, err := l.db.Exec(fmt.Sprintf(`
 INSERT INTO %[1]s.messages(topic,uuid,payload,metadata,interruptions,consecutive_interruptions,recent_interruptions)
 VALUES ('labels','readonly-interruption','private-body','{}',1,1,ARRAY[clock_timestamp()]);
 INSERT INTO %[1]s.operations_audit(service,issuer,actor,action,topic,queue_id,revision,reason,result)
 SELECT 'shipping','token','reader','replay','labels',i,'','unspecified','denied' FROM generate_series(5,27) AS i;
 INSERT INTO %[1]s.operations_audit(service,issuer,actor,action,topic,queue_id,revision,reason,result)
 VALUES ('shipping','token','hidden-actor','hold','stock',1,'','investigation','held'),
 ('billing','token','hidden-actor','hold','orders',1,'','investigation','held');`, l.prefix))
	require.NoError(t, err)
}
