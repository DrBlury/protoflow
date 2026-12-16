package runtime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	operatorLoginCookie   = "__Host-protoflow-login"
	operatorSessionCookie = "__Host-protoflow-session"
	operatorHeader        = "X-Protoflow-Session"
	operatorBinding       = "X-Protoflow-Binding"
)

func (s *Service) registerOperatorLogin(port int) {
	p := s.operations.oidc
	s.RegisterHTTPHandler(port, "POST /api/auth/start", p.sameSite(p.start))
	s.RegisterHTTPHandler(port, "GET "+operatorCallback, http.HandlerFunc(p.callback))
	s.RegisterHTTPHandler(port, "POST /api/auth/logout", p.sameSite(p.logout))
}

func operatorHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "application/json")
}

// Cookie requests are same-origin fetches. Reject cross-origin form posts,
// navigations and simple requests, even if a reverse proxy terminates TLS.
func (p *operatorLogin) sameOrigin(r *http.Request) bool {
	if !strings.EqualFold("https://"+r.Host, p.config.Origin) || !sameOriginRequest(r) {
		return false
	}
	if values := r.Header.Values(operatorHeader); len(values) != 1 || values[0] != "1" {
		return false
	}
	if r.Method == http.MethodGet && len(r.Header.Values("Origin")) == 0 {
		return true
	}
	return strings.EqualFold(r.Header.Get("Origin"), p.config.Origin)
}

func (p *operatorLogin) sameSite(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		operatorHeaders(w)
		if !p.sameOrigin(r) || len(r.Header.Values("Authorization")) != 0 {
			operationError(w, http.StatusForbidden)
			return
		}
		if _, ok := operationQuery(r); !ok {
			operationError(w, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		fn(w, r.WithContext(ctx))
	}
}

func operatorCookie(w http.ResponseWriter, name, value string, seconds int) {
	policy := http.SameSiteStrictMode
	if name == operatorLoginCookie {
		policy = http.SameSiteLaxMode
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: policy, MaxAge: seconds})
}

func operatorHandle(r *http.Request, name string) string {
	cookies := r.CookiesNamed(name)
	if len(cookies) != 1 || !validHandle(cookies[0].Value) {
		return ""
	}
	return cookies[0].Value
}

func validHandle(value string) bool {
	if len(value) != 43 {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(raw) == 32
}

// The raw verifier exists only in an HTTP-only browser cookie and the token
// request. State and nonce are public, independent of the session identifier.
func challenge(verifier, state string) [32]byte {
	return sha256.Sum256([]byte("login:" + verifier + ":" + state))
}

func loginNonce(verifier, state string) string {
	hash := sha256.Sum256([]byte("nonce:" + verifier + ":" + state))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}

func sessionDigest(handle string) [32]byte {
	return sha256.Sum256([]byte("session:" + handle))
}

// Cookies are shared across tabs. Bind a reviewed action to the same login
// that fetched the page so a second sign-in cannot change its audit actor.
// The binding is neither the credential nor its stored digest.
func sessionBinding(handle string) string {
	hash := sha256.Sum256([]byte("view:" + handle))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}

func (p *operatorLogin) start(w http.ResponseWriter, r *http.Request) {
	if !p.revoke(w, r) {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	verifier, state := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	err := p.store.StoreOperatorSession(r.Context(), challenge(verifier, state), p.scope, "", nil, time.Now().Add(operatorLoginLife))
	if err != nil {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	operatorCookie(w, operatorLoginCookie, verifier, int(operatorLoginLife/time.Second))
	url := p.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(loginNonce(verifier, state)))
	_ = json.NewEncoder(w).Encode(map[string]string{"url": url})
}

func (p *operatorLogin) callback(w http.ResponseWriter, r *http.Request) {
	operatorHeaders(w)
	if r.Method != http.MethodGet || !strings.EqualFold("https://"+r.Host, p.config.Origin) {
		operationError(w, http.StatusForbidden)
		return
	}
	// No OAuth parameters, error strings or credentials in the redirect.
	target := "/#signin-failed"
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if p.complete(w, r.WithContext(ctx)) {
		target = "/#stream"
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

func (p *operatorLogin) complete(w http.ResponseWriter, r *http.Request) bool {
	q := p.callbackQuery(r)
	if q == nil {
		return false
	}
	verifier, state := operatorHandle(r, operatorLoginCookie), q.Get("state")
	if verifier == "" || p.store.ConsumeOperatorChallenge(r.Context(), challenge(verifier, state), p.scope) != nil {
		return false
	}
	operatorCookie(w, operatorLoginCookie, "", -1)
	subject, groups, expires, ok := p.exchange(r.Context(), q.Get("code"), verifier, loginNonce(verifier, state))
	seconds := int(time.Until(expires) / time.Second)
	if !ok || seconds < 1 {
		return false
	}
	handle := oauth2.GenerateVerifier()
	if p.store.StoreOperatorSession(r.Context(), sessionDigest(handle), p.scope, subject, groups, expires) != nil {
		return false
	}
	operatorCookie(w, operatorSessionCookie, handle, seconds)
	return true
}

func (p *operatorLogin) callbackQuery(r *http.Request) url.Values {
	if len(r.URL.RawQuery) > 8192 {
		return nil
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["state"]) != 1 || !validHandle(q.Get("state")) ||
		len(q["code"]) != 1 || q.Get("code") == "" || q.Has("error") {
		return nil
	}
	if iss, present := q["iss"]; present && (len(iss) != 1 || iss[0] != p.config.Issuer) {
		return nil
	}
	return q
}

func (p *operatorLogin) revoke(w http.ResponseWriter, r *http.Request) bool {
	handle := operatorHandle(r, operatorSessionCookie)
	if handle != "" && p.store.RevokeOperatorSession(r.Context(), sessionDigest(handle), p.scope) != nil {
		return false
	}
	operatorCookie(w, operatorSessionCookie, "", -1)
	return true
}

func (p *operatorLogin) logout(w http.ResponseWriter, r *http.Request) {
	if !p.revoke(w, r) {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	operatorCookie(w, operatorLoginCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (p *operatorLogin) authenticate(r *http.Request) (OperationsIdentity, int) {
	handle := operatorHandle(r, operatorSessionCookie)
	if handle == "" {
		return OperationsIdentity{}, http.StatusUnauthorized
	}
	if !p.sameOrigin(r) {
		return OperationsIdentity{}, http.StatusForbidden
	}
	binding := sessionBinding(handle)
	if values := r.Header.Values(operatorBinding); r.Method == http.MethodPost || len(values) != 0 {
		if len(values) != 1 || values[0] != binding {
			return OperationsIdentity{}, http.StatusForbidden
		}
	}
	subject, groups, expires, err := p.store.OperatorSession(r.Context(), sessionDigest(handle), p.scope)
	if errors.Is(err, sql.ErrNoRows) {
		return OperationsIdentity{}, http.StatusUnauthorized
	}
	if err != nil {
		return OperationsIdentity{}, http.StatusServiceUnavailable
	}
	if !expires.After(time.Now()) {
		return OperationsIdentity{}, http.StatusUnauthorized
	}
	user, ok := p.identity(subject, groups)
	if !ok {
		return OperationsIdentity{}, http.StatusForbidden
	}
	user.binding, user.expires = binding, expires
	return user, http.StatusOK
}
