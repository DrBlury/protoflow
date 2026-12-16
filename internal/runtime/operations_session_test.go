package runtime

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/drblury/protoflow/dashboard"
	conf "github.com/drblury/protoflow/internal/runtime/config"
	"github.com/drblury/protoflow/transport/postgres"
)

type operationsLab struct {
	issuer         *testIssuer
	db             *sql.DB
	schema, prefix string
}

func newOperationsLab(t *testing.T) *operationsLab {
	t.Helper()
	dsn := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("use scripts/test-brokers.sh for disposable PostgreSQL")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := "ops_" + strings.ToLower(rand.Text())
	prefix := pq.QuoteIdentifier(schema)
	_, err = db.Exec("CREATE SCHEMA " + prefix)
	require.NoError(t, err)
	t.Cleanup(func() {
		defer db.Close()
		_, err := db.Exec("DROP SCHEMA " + prefix + " CASCADE")
		require.NoError(t, err)
	})
	return &operationsLab{newTestIssuer(t), db, schema, prefix}
}

func (l *operationsLab) start(t *testing.T, cfg OperationsOIDC, tokens bool) (http.Handler, func()) {
	t.Helper()
	port, err := getFreePort()
	require.NoError(t, err)
	c := &conf.Config{PubSubSystem: "postgres", PostgresURL: os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"), WebUIEnabled: true,
		WebUIPort: port, HTTPBindHost: "127.0.0.1", WebUICORSAllowedOrigins: []string{"*"}}
	if tokens {
		c.OperationsToken = operatorKey()
		c.OperationsReadToken = readerKey()
	}
	svc, err := TryNewService(c, newTestLogger(), t.Context(), ServiceDependencies{
		TransportFactory: crashFactory{l.schema}, PostgresTransactions: true, PublishOnly: true, OperationsOIDC: &cfg,
		Dashboard: dashboard.WithGuide("Shipping", dashboard.Guide{ExtraLink: dashboard.Link{Path: "/deliveries", Name: "Deliveries"}}),
	})
	require.NoError(t, err)
	for _, topic := range []string{"orders", "labels", "stock"} {
		require.NoError(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
			Name: "handler-" + topic, ConsumeQueue: topic, PublishQueue: "private.output",
			Handler: func(*message.Message) ([]*message.Message, error) { return nil, nil },
		}))
	}
	require.NoError(t, svc.RegisterOperation("POST", "/api/custom/work/{topic}", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := OperationAccess(r.Context())
		if !ok || !actor.CanReplay(r.PathValue("topic")) {
			operationError(w, 403)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"actor": actor.Actor})
	}))
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(t.Context()) }()
	stop := sync.OnceFunc(func() { stopTestService(t, svc, done) })
	t.Cleanup(stop)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	require.NoError(t, svc.WaitReady(ctx))
	return svc.httpServers[port], stop
}

func (l *operationsLab) seed(t *testing.T) {
	t.Helper()
	_, err := l.db.Exec(fmt.Sprintf(`
 INSERT INTO %[1]s.dead_letter_queue(uuid,original_topic,payload,metadata,error_message)
 VALUES ('order-one','orders','private-body','{"private": "credential"}','private-error'),
 ('label-one','labels','private-label','{}','private-error'),
 ('stock-one','stock','private-stock','{}','private-error');
 INSERT INTO %[1]s.messages(topic,uuid,payload,metadata,interruptions,consecutive_interruptions,recent_interruptions)
 VALUES ('orders','needs-review','private-body','{"correlation_id":"request-17"}',3,2,ARRAY[clock_timestamp(),clock_timestamp(),clock_timestamp()]),
  ('stock','hidden-review','private-body','{}',1,1,ARRAY[clock_timestamp()]);
 INSERT INTO %[1]s.activity(kind,instance,handler,topic,message_id,correlation_id,duration_ms)
 VALUES ('published','api','handler-orders','orders','visible','trace',2),
 ('published','api','handler-stock','stock','hidden','trace',1);
 `, l.prefix))
	require.NoError(t, err)
}

func consoleRequest(method, path string, cookie *http.Cookie, reason string) *http.Request {
	r := httptest.NewRequest(method, consoleOrigin+path, nil)
	r.Header.Set("Origin", consoleOrigin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set(operatorHeader, "1")
	if reason != "" {
		r.Header.Set("X-Protoflow-Reason", reason)
	}
	if cookie != nil {
		r.AddCookie(cookie)
		if cookie.Name == operatorSessionCookie && method == http.MethodPost {
			r.Header.Set(operatorBinding, sessionBinding(cookie.Value))
		}
	}
	return r
}

func serveConsole(web http.Handler, r *http.Request) *httptest.ResponseRecorder {
	out := httptest.NewRecorder()
	web.ServeHTTP(out, r)
	return out
}

func responseCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name != name || cookie.MaxAge <= 0 {
			continue
		}
		require.True(t, cookie.Secure && cookie.HttpOnly)
		require.Empty(t, cookie.Domain)
		require.Equal(t, "/", cookie.Path)
		require.True(t, validHandle(cookie.Value))
		return cookie
	}
	t.Fatal("missing secure cookie")
	return nil
}

func (l *operationsLab) login(t *testing.T, a, b http.Handler, who string) *http.Cookie {
	t.Helper()
	start := serveConsole(a, consoleRequest("POST", "/api/auth/start", nil, ""))
	require.Equal(t, 200, start.Code)
	require.NotContains(t, start.Body.String(), l.issuer.secret)
	cookie := responseCookie(t, start, operatorLoginCookie)
	require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	var redirect struct{ URL string }
	require.NoError(t, json.Unmarshal(start.Body.Bytes(), &redirect))
	link, err := url.Parse(redirect.URL)
	require.NoError(t, err)
	require.Equal(t, l.issuer.server.URL+"/authorize", link.Scheme+"://"+link.Host+link.Path)
	require.NotContains(t, redirect.URL, cookie.Value)
	q := link.Query()
	require.Equal(t, "openid groups", q.Get("scope"))
	require.Equal(t, "code", q.Get("response_type"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	require.True(t, validHandle(q.Get("state")) && validHandle(q.Get("nonce")))
	code := l.issuer.ticket(loginTicket{q.Get("code_challenge"), q.Get("nonce"), q.Get("redirect_uri"), who})
	path := operatorCallback + "?code=" + code + "&state=" + q.Get("state")
	wrongCookie := &http.Cookie{Name: operatorLoginCookie, Value: oauth2.GenerateVerifier()}
	require.Equal(t, "/#signin-failed", serveConsole(b, consoleRequest("GET", path, wrongCookie, "")).Header().Get("Location"))
	changed := operatorCallback + "?code=" + code + "&state=" + oauth2.GenerateVerifier()
	require.Equal(t, "/#signin-failed", serveConsole(b, consoleRequest("GET", changed, cookie, "")).Header().Get("Location"))
	wrong := serveConsole(b, consoleRequest("GET", path+"&state=other", cookie, ""))
	require.Equal(t, "/#signin-failed", wrong.Header().Get("Location"))
	wrong = serveConsole(b, consoleRequest("GET", path+"&iss=https://wrong.invalid", cookie, ""))
	require.Equal(t, "/#signin-failed", wrong.Header().Get("Location"))
	require.Equal(t, "/#signin-failed", serveConsole(b, consoleRequest("GET", path, nil, "")).Header().Get("Location"))
	r := consoleRequest("GET", path, cookie, "")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	finish := serveConsole(b, r)
	require.Equal(t, 303, finish.Code)
	require.Equal(t, "/#stream", finish.Header().Get("Location"))
	require.Empty(t, finish.Body.String())
	session := responseCookie(t, finish, operatorSessionCookie)
	require.Equal(t, http.SameSiteStrictMode, session.SameSite)
	require.LessOrEqual(t, session.MaxAge, 900)
	require.NotEqual(t, session.Value, cookie.Value)
	require.Equal(t, "/#signin-failed", serveConsole(a, consoleRequest("GET", path, cookie, "")).Header().Get("Location"))
	return session
}

func TestOIDCSessionBoundaries(t *testing.T) {
	lab := newOperationsLab(t)
	cfg := lab.issuer.config()
	a, _ := lab.start(t, cfg, true)
	b, _ := lab.start(t, cfg, true)
	lab.seed(t)
	for _, bad := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del(operatorHeader) },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.Host = "attacker.invalid" },
		func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Add("Origin", consoleOrigin) },
	} {
		r := consoleRequest("POST", "/api/auth/start", nil, "")
		bad(r)
		require.Equal(t, 403, serveConsole(a, r).Code)
	}
	anonymous := serveConsole(a, httptest.NewRequest("GET", consoleOrigin+"/api/handlers", nil))
	require.JSONEq(t, "[]", anonymous.Body.String())
	require.Equal(t, "oidc-token", anonymous.Header().Get("X-Protoflow-Login"))
	require.Empty(t, anonymous.Header().Get("Access-Control-Allow-Origin"))
	session := lab.login(t, a, b, "riley")
	get := func(path string) *httptest.ResponseRecorder {
		return serveConsole(b, consoleRequest("GET", path, session, ""))
	}
	for _, path := range []string{"/api/handlers", "/api/events", "/api/dlq/summary", "/api/dlq?topic=orders", "/api/interruptions", "/api/audit"} {
		reply := get(path)
		require.Equal(t, 200, reply.Code, path)
		require.Empty(t, reply.Header().Get("Access-Control-Allow-Origin"))
		for _, secret := range []string{"stock", "hidden", "private", "credential", session.Value, cfg.ClientSecret, "secret-unrelated-membership"} {
			require.NotContains(t, reply.Body.String(), secret)
		}
	}
	for _, path := range []string{"/api/dlq?topic=stock", "/api/interruptions?topic=stock", "/api/audit?topic=stock"} {
		require.Equal(t, 404, get(path).Code)
	}
	flow := get("/api/events?limit=1&correlation_id=trace")
	binding := flow.Header().Get(operatorBinding)
	require.Equal(t, sessionBinding(session.Value), binding)
	require.NotEqual(t, session.Value, binding)
	require.NotEmpty(t, flow.Header().Get("X-Protoflow-TTL"))
	require.Contains(t, flow.Body.String(), `"message_id":"visible"`)
	require.Contains(t, flow.Body.String(), `"replay_topics":["orders"]`)
	require.Contains(t, flow.Body.String(), `"actor":"riley"`)
	require.JSONEq(t, `{"actor":"riley"}`, serveConsole(a, consoleRequest("POST", "/api/custom/work/orders", session, "")).Body.String())
	require.Equal(t, 403, serveConsole(b, consoleRequest("POST", "/api/custom/work/labels", session, "")).Code)
	for _, bad := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del(operatorHeader) },
		func(r *http.Request) { r.Header.Add(operatorHeader, "1") },
		func(r *http.Request) { r.Header.Del(operatorBinding) },
		func(r *http.Request) { r.Header.Add(operatorBinding, binding) },
		func(r *http.Request) { r.Header.Set(operatorBinding, oauth2.GenerateVerifier()) },
		func(r *http.Request) { r.Header.Set("Origin", "http://console.unit.test") },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Host = "other.invalid" },
	} {
		r := consoleRequest("POST", "/api/custom/work/orders", session, "")
		bad(r)
		require.Equal(t, 403, serveConsole(a, r).Code)
	}
	r := consoleRequest("GET", "/api/events", session, "")
	r.Header.Set("Authorization", "Bearer invalid")
	require.Equal(t, 401, serveConsole(a, r).Code)
	r = consoleRequest("GET", "/api/events", session, "")
	r.AddCookie(session)
	require.Equal(t, 401, serveConsole(a, r).Code)
	var serialized string
	require.NoError(t, lab.db.QueryRow("SELECT row_to_json(s)::text FROM "+lab.prefix+".operations_sessions s WHERE subject='riley'").Scan(&serialized))
	for _, secret := range []string{session.Value, cfg.ClientSecret, "secret-unrelated-membership", "sensitive-fake-credential"} {
		require.NotContains(t, serialized, secret)
	}
	changed := lab.issuer.config()
	changed.Grants[1].Role = "read"
	restricted, _ := lab.start(t, changed, false)
	require.Equal(t, 401, serveConsole(restricted, consoleRequest("GET", "/api/events", session, "")).Code)
	require.Equal(t, 204, serveConsole(a, consoleRequest("POST", "/api/auth/logout", session, "")).Code)
	require.Equal(t, 401, get("/api/events").Code)
	session = lab.login(t, a, b, "riley")
	r = consoleRequest("POST", "/api/custom/work/orders", session, "")
	r.Header.Set(operatorBinding, binding)
	require.Equal(t, 403, serveConsole(a, r).Code, "a different login replaced the reviewed session")
	r = consoleRequest("GET", "/api/events", session, "")
	r.Header.Set(operatorBinding, binding)
	require.Equal(t, 403, serveConsole(b, r).Code)
	// #nosec G202 -- the test generates and quotes a fresh schema name.
	_, err := lab.db.Exec("UPDATE " + lab.prefix + ".operations_sessions SET expires_at=now()-interval '10 seconds'")
	require.NoError(t, err)
	require.Equal(t, 401, get("/api/events").Code)
}

// Write is deliberately unreachable for the client. A lost response must
// not lose the audit record or make a second successful replay possible.
type lostReply struct{ *httptest.ResponseRecorder }

func (w lostReply) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestOIDCAuditedReplaySurvivesReplacement(t *testing.T) {
	lab := newOperationsLab(t)
	cfg := lab.issuer.config()
	a, stopA := lab.start(t, cfg, false)
	b, stopB := lab.start(t, cfg, false)
	lab.seed(t)
	sam := lab.login(t, a, b, "sam")
	riley := lab.login(t, b, a, "riley")
	alex := lab.login(t, a, b, "alex")
	outsider := lab.login(t, a, b, "stock-manager")
	page := serveConsole(b, consoleRequest("GET", "/api/dlq?topic=orders", riley, ""))
	var letters struct{ Items []reviewedDelivery }
	require.NoError(t, json.Unmarshal(page.Body.Bytes(), &letters))
	require.Len(t, letters.Items, 1)
	row := letters.Items[0]
	url := fmt.Sprintf("/api/dlq/%d/replay?topic=orders", row.ID)
	path := url + "&revision=" + row.Revision
	post := func(who *http.Cookie, path, reason string) int {
		return serveConsole(a, consoleRequest("POST", path, who, reason)).Code
	}
	require.Equal(t, 403, post(sam, path, "fault-fixed"))
	require.Equal(t, 403, post(outsider, path, "fault-fixed"))
	require.Equal(t, 400, post(riley, url, "fault-fixed"))
	require.Equal(t, 400, post(riley, path, ""))
	require.Equal(t, 400, post(riley, path, lab.issuer.secret))
	require.Equal(t, 412, post(riley, url+"&revision="+strings.Repeat("0", 64), "fault-fixed"))
	// Even a trigger which silently drops a successful audit insert must
	// roll the move back, leaving the original delivery available for repair.
	_, err := lab.db.Exec(fmt.Sprintf(`
 CREATE FUNCTION %[1]s.skip_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.result='replayed' THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER skip_audit BEFORE INSERT ON %[1]s.operations_audit
 FOR EACH ROW EXECUTE FUNCTION %[1]s.skip_audit()`, lab.prefix))
	require.NoError(t, err)
	require.Equal(t, 503, post(riley, path, "fault-fixed"))
	require.JSONEq(t, page.Body.String(), serveConsole(a, consoleRequest("GET", "/api/dlq?topic=orders", alex, "")).Body.String())
	_, err = lab.db.Exec("DROP TRIGGER skip_audit ON " + lab.prefix + ".operations_audit")
	require.NoError(t, err)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for j, web := range []http.Handler{a, b} {
		wg.Go(func() {
			lost := lostReply{httptest.NewRecorder()}
			web.ServeHTTP(lost, consoleRequest("POST", path, []*http.Cookie{riley, alex}[j], "fault-fixed"))
			codes[j] = lost.Code
		})
	}
	wg.Wait()
	require.ElementsMatch(t, []int{200, 404}, codes)
	winner := "riley"
	if codes[1] == 200 {
		winner = "alex"
	}
	stopA()
	stopB()
	c, _ := lab.start(t, cfg, false)
	audit := serveConsole(c, consoleRequest("GET", "/api/audit?topic=orders", sam, ""))
	require.Equal(t, 200, audit.Code)
	var history struct{ Items []postgres.RecordedOperation }
	require.NoError(t, json.Unmarshal(audit.Body.Bytes(), &history))
	events := map[string]int{}
	for _, event := range history.Items {
		events[event.Result]++
		require.Equal(t, "shipping", event.Service)
		require.Equal(t, lab.issuer.server.URL, event.Issuer)
		require.Equal(t, "replay", event.Action)
		if event.Result == "replayed" {
			require.Equal(t, winner, event.Actor)
			require.Equal(t, row.Revision, event.Revision)
			require.Equal(t, "fault-fixed", event.Reason)
		}
	}
	require.Equal(t, map[string]int{"denied": 2, "invalid": 3, "stale": 1, "unconfirmed": 1, "replayed": 1, "gone": 1}, events)
	for _, s := range []string{sam.Value, riley.Value, alex.Value, cfg.ClientSecret, "private", "credential", "secret-unrelated-membership"} {
		require.NotContains(t, audit.Body.String(), s)
	}
	actorScope := serveConsole(c, consoleRequest("GET", "/api/audit", outsider, ""))
	require.JSONEq(t, `{"items":[]}`, actorScope.Body.String())
	require.Equal(t, 404, serveConsole(c, consoleRequest("POST", path, riley, "duplicate-checked")).Code)
	var moved int
	require.NoError(t, lab.db.QueryRow("SELECT count(*) FROM "+lab.prefix+".messages WHERE uuid='order-one'").Scan(&moved))
	require.Equal(t, 1, moved)
}
