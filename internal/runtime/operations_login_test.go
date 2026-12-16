package runtime

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	conf "github.com/drblury/protoflow/internal/runtime/config"
)

const consoleOrigin = "https://console.unit.test"

type loginTicket struct{ challenge, nonce, redirect, who string }

// A real TLS discovery server and signing key. Codes are single use, bound
// to the redirect URI and the PKCE challenge from the sign-in request.
type testIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	secret string
	mu     sync.Mutex
	codes  map[string]loginTicket
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	i := &testIssuer{key: key, secret: rand.Text() + rand.Text(), codes: map[string]loginTicket{}}
	routes := http.NewServeMux()
	routes.HandleFunc("GET /.well-known/openid-configuration", i.discovery)
	routes.HandleFunc("GET /keys", i.keys)
	routes.HandleFunc("GET /authorize", i.authorize)
	routes.HandleFunc("POST /token", i.token)
	i.server = httptest.NewTLSServer(routes)
	t.Cleanup(i.server.Close)
	return i
}

func (i *testIssuer) config() OperationsOIDC {
	roots := x509.NewCertPool()
	roots.AddCert(i.server.Certificate())
	return OperationsOIDC{
		Issuer: i.server.URL, RootCAs: roots, Origin: consoleOrigin, ClientID: "operations-console", ClientSecret: i.secret,
		Service: "shipping", GroupClaim: "team", Scopes: []string{"groups"},
		Grants: []OperationsGrant{
			{Service: "shipping", Subject: "sam", Role: "read", Topics: []string{"orders"}},
			{Service: "shipping", Group: "on-call", Role: "replay", Topics: []string{"orders"}},
			{Service: "shipping", Group: "on-call", Role: "read", Topics: []string{"labels"}},
			{Service: "shipping", Group: "store", Role: "replay", Topics: []string{"stock"}},
			{Service: "billing", Group: "on-call", Role: "replay", Topics: []string{"*"}},
		},
	}
}

func (i *testIssuer) discovery(w http.ResponseWriter, _ *http.Request) {
	origin := i.server.URL
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer": origin, "authorization_endpoint": origin + "/authorize", "token_endpoint": origin + "/token",
		"jwks_uri": origin + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic"},
	})
}

func (i *testIssuer) keys(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &i.key.PublicKey, KeyID: "one", Use: "sig", Algorithm: "RS256"}}})
}

func (i *testIssuer) ticket(t loginTicket) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	code := rand.Text()
	i.codes[code] = t
	return code
}

func (i *testIssuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	callback, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || callback.Scheme != "https" || callback.Hostname() != "localhost" || callback.Path != operatorCallback ||
		q.Get("client_id") != "operations-console" || q.Get("response_type") != "code" ||
		q.Get("code_challenge_method") != "S256" || !validHandle(q.Get("code_challenge")) ||
		!validHandle(q.Get("nonce")) || !validHandle(q.Get("state")) {
		http.Error(w, "invalid authorization", 400)
		return
	}
	code := i.ticket(loginTicket{q.Get("code_challenge"), q.Get("nonce"), callback.String(), "riley"})
	callback.RawQuery = url.Values{"state": {q.Get("state")}, "code": {code}, "iss": {i.server.URL}}.Encode()
	http.Redirect(w, r, callback.String(), http.StatusSeeOther)
}

func (i *testIssuer) token(w http.ResponseWriter, r *http.Request) {
	user, pass, ok := r.BasicAuth()
	if !ok || user != "operations-console" || pass != i.secret || r.ParseForm() != nil {
		http.Error(w, "invalid client", http.StatusUnauthorized)
		return
	}
	q := r.PostForm
	i.mu.Lock()
	ticket, found := i.codes[q.Get("code")]
	delete(i.codes, q.Get("code"))
	i.mu.Unlock()
	if !found || q.Get("grant_type") != "authorization_code" || q.Get("redirect_uri") != ticket.redirect ||
		oauth2.S256ChallengeFromVerifier(q.Get("code_verifier")) != ticket.challenge {
		http.Error(w, "invalid code", 400)
		return
	}
	signed, err := i.proof(ticket)
	if err != nil {
		http.Error(w, "signing error", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "sensitive-fake-credential", "id_token": signed, "token_type": "Bearer"})
}

func (i *testIssuer) proof(t loginTicket) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "one"))
	if err != nil {
		return "", err
	}
	now := time.Now()
	claims := map[string]any{
		"sub": t.who, "iss": i.server.URL, "aud": "operations-console", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		"nonce": t.nonce, "team": []string{"on-call", "secret-unrelated-membership"},
	}
	switch t.who {
	case "sam", "unknown":
		delete(claims, "team")
	case "stock-manager":
		claims["team"] = []string{"store"}
	case "bad-issuer":
		claims["iss"] = "https://example.invalid"
	case "bad-audience":
		claims["aud"] = "unknown"
	case "bad-azp":
		claims["azp"] = "wrong"
	case "missing-azp":
		claims["aud"] = []string{"operations-console", "other"}
	case "untrusted-audience":
		claims["aud"] = []string{"operations-console", "other"}
		claims["azp"] = "operations-console"
	case "bad-nonce":
		claims["nonce"] = "no"
	case "missing-subject":
		delete(claims, "sub")
	case "bad-group":
		claims["team"] = "on-call"
	case "bad-at-hash":
		claims["at_hash"] = "incorrect"
	case "future":
		claims["iat"] = now.Add(time.Hour).Unix()
	case "expired":
		claims["exp"] = now.Add(-time.Hour).Unix()
	case "bad-signature":
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return "", err
		}
		signer, err = jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
		if err != nil {
			return "", err
		}
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signed, err := signer.Sign(body)
	if err != nil {
		return "", err
	}
	return signed.CompactSerialize()
}

func TestOIDCVerificationAndPolicy(t *testing.T) {
	i := newTestIssuer(t)
	cfg := i.config()
	o := newOperations(operatorKey(), readerKey(), nil)
	p, err := o.configureLogin(t.Context(), &cfg, nil)
	require.NoError(t, err)
	o.oidc = p
	cfg.Grants[1].Topics[0] = "*"
	cfg.Grants[2].Role = "replay"
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(data), i.secret)
	for _, who := range []string{"riley", "sam", "unknown", "bad-issuer", "bad-audience", "bad-azp", "missing-azp", "untrusted-audience", "bad-nonce", "missing-subject", "bad-group", "bad-at-hash", "future", "expired", "bad-signature", readerKey(), i.secret} {
		verifier, nonce := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
		code := i.ticket(loginTicket{oauth2.S256ChallengeFromVerifier(verifier), nonce, p.oauth.RedirectURL, who})
		subject, memberships, expiry, ok := p.exchange(t.Context(), code, verifier, nonce)
		if who != "riley" && who != "sam" {
			require.False(t, ok)
			continue
		}
		require.True(t, ok)
		require.Equal(t, who, subject)
		require.NotContains(t, memberships, "secret-unrelated-membership")
		require.WithinDuration(t, time.Now().Add(15*time.Minute), expiry, 5*time.Second)
		user, approved := p.identity(subject, memberships)
		require.True(t, approved)
		require.True(t, user.CanRead("orders"))
		require.Equal(t, who == "riley", user.CanReplay("orders"))
		require.Equal(t, who == "riley", user.CanRead("labels"))
		require.False(t, user.CanReplay("labels"))
		require.False(t, user.CanRead("stock"))
		require.False(t, user.CanReplay("stock"))
		require.False(t, user.CanRead("orders.private"))
		require.False(t, user.CanReplay(""))
	}
}

func TestOIDCCodeBinding(t *testing.T) {
	i := newTestIssuer(t)
	cfg := i.config()
	p, err := newOperations("", "", nil).configureLogin(t.Context(), &cfg, nil)
	require.NoError(t, err)
	verifier, nonce := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	ticket := loginTicket{oauth2.S256ChallengeFromVerifier(verifier), nonce, p.oauth.RedirectURL, "riley"}
	_, _, _, ok := p.exchange(t.Context(), i.ticket(ticket), oauth2.GenerateVerifier(), nonce)
	require.False(t, ok, "PKCE verifier must match the challenge")
	code := i.ticket(ticket)
	_, _, _, ok = p.exchange(t.Context(), code, verifier, nonce)
	require.True(t, ok)
	_, _, _, ok = p.exchange(t.Context(), code, verifier, nonce)
	require.False(t, ok, "the same authorization code cannot create a second session")
}

func TestOIDCRejectsInvalidConfiguration(t *testing.T) {
	i := newTestIssuer(t)
	for _, change := range []func(*OperationsOIDC){
		func(c *OperationsOIDC) { c.Issuer = "http://issuer.test" },
		func(c *OperationsOIDC) { c.Origin += ":8080/other" },
		func(c *OperationsOIDC) { c.Origin = "https://person@example.com" },
		func(c *OperationsOIDC) { c.Origin += "?param=1" },
		func(c *OperationsOIDC) { c.ClientSecret = "" },
		func(c *OperationsOIDC) { c.ClientSecret = operatorKey() },
		func(c *OperationsOIDC) { c.Scopes = []string{"offline_access"} },
		func(c *OperationsOIDC) { c.GroupClaim = "email" },
		func(c *OperationsOIDC) { c.Service = "other" },
		func(c *OperationsOIDC) { c.Grants[0].Role = "admin" },
		func(c *OperationsOIDC) { c.Grants[0].Group = "also" },
		func(c *OperationsOIDC) { c.Grants[0].Topics = nil },
		func(c *OperationsOIDC) { c.Grants[0].Topics = []string{"prefix.*"} },
		func(c *OperationsOIDC) { c.Grants[0].Topics = []string{"*", "orders"} },
		func(c *OperationsOIDC) { c.Grants[0].Topics = []string{readerKey()} },
	} {
		c := i.config()
		change(&c)
		_, err := newOperations(operatorKey(), readerKey(), nil).configureLogin(t.Context(), &c, nil)
		require.Error(t, err)
		require.NotContains(t, err.Error(), i.secret)
	}
	cfg := i.config()
	for _, deps := range []ServiceDependencies{{OperationsOIDC: &cfg}, {OperationsHistory: true}} {
		_, err := TryNewService(&conf.Config{WebUIEnabled: true}, newTestLogger(), t.Context(), deps)
		require.Error(t, err)
		require.NotContains(t, err.Error(), i.secret)
	}
}

func TestOperationRouteIdentity(t *testing.T) {
	s, err := TryNewService(&conf.Config{WebUIEnabled: true, OperationsToken: operatorKey(), OperationsReadToken: readerKey()}, newTestLogger(), t.Context(), ServiceDependencies{OperationsService: "orders"})
	require.NoError(t, err)
	defer s.Stop()
	require.Error(t, s.RegisterOperation("POST", "/api/events", func(http.ResponseWriter, *http.Request) {}))
	require.Error(t, s.RegisterOperation("DELETE", "/api/custom/purge", func(http.ResponseWriter, *http.Request) {}))
	require.Error(t, s.RegisterOperation("GET", "/api/custom/broken/{", func(http.ResponseWriter, *http.Request) {}))
	for _, verb := range []string{"GET", "POST"} {
		pattern := "/api/hatch/inspect/{topic}"
		fn := func(w http.ResponseWriter, r *http.Request) {
			user, ok := OperationAccess(r.Context())
			if !ok || !user.CanRead(r.PathValue("topic")) {
				operationError(w, 403)
				return
			}
			_, _ = fmt.Fprintf(w, "%s %s %s %t", user.Actor, user.Issuer, user.Service, user.CanReplay(r.PathValue("topic")))
		}
		require.NoError(t, s.RegisterOperation(verb, pattern, fn))
		require.Error(t, s.RegisterOperation(verb, pattern, fn))
	}
	_, ok := OperationAccess(context.Background())
	require.False(t, ok)
	s.StartWebUIServer()
	web := s.httpServers[8081]
	check := func(method, key string) string {
		req := httptest.NewRequest(method, "/api/hatch/inspect/jobs", strings.NewReader(`{"good":true}`))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		web.ServeHTTP(rec, req)
		if rec.Code != 200 {
			return http.StatusText(rec.Code)
		}
		return rec.Body.String()
	}
	require.Equal(t, "Unauthorized", check("GET", ""))
	require.Equal(t, "reader token orders false", check("GET", readerKey()))
	require.Equal(t, "Forbidden", check("POST", readerKey()))
	require.Equal(t, "operator token orders true", check("POST", operatorKey()))
}
