package runtime

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/drblury/protoflow/transport/postgres"
)

const (
	operatorCallback    = "/api/auth/callback"
	operatorLoginLife   = 5 * time.Minute
	operatorSessionLife = 15 * time.Minute
)

type operatorLogin struct {
	config     OperationsOIDC
	scope      [32]byte
	store      *postgres.Transport
	httpClient *http.Client
	oauth      oauth2.Config
	verifier   *oidc.IDTokenVerifier
	operations *operations
}

func (o *operations) configureLogin(ctx context.Context, input *OperationsOIDC, store *postgres.Transport) (*operatorLogin, error) {
	cfg := *input
	if cfg.GroupClaim == "" {
		cfg.GroupClaim = "groups"
	}
	if err := o.validateLogin(cfg); err != nil {
		return nil, err
	}
	cfg.Scopes = slices.Clone(cfg.Scopes)
	cfg.Grants = slices.Clone(cfg.Grants)
	for j := range cfg.Grants {
		cfg.Grants[j].Topics = slices.Clone(cfg.Grants[j].Topics)
	}
	// Each login is bound to the exact issuer, service, origin, client and
	// grant configuration, even across a rollout. No secret goes into scope.
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.New("protoflow: invalid OIDC configuration")
	}
	p := &operatorLogin{
		config: cfg, scope: sha256.Sum256(data), store: store,
		httpClient: issuerClient(cfg.RootCAs), operations: o,
	}
	if err = p.discover(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func secureEndpoint(raw string, origin bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#\\") || len(raw) > 1024 {
		return false
	}
	return !origin || raw == "https://"+u.Host
}

func (o *operations) validateLogin(c OperationsOIDC) error {
	switch {
	case !secureEndpoint(c.Issuer, false) || !secureEndpoint(c.Origin, true):
		return errors.New("protoflow: use an HTTPS OIDC issuer and an exact HTTPS console origin without a path")
	case o.identifier(c.ClientID) == "" || c.ClientSecret == "" || strings.TrimSpace(c.ClientSecret) != c.ClientSecret || len(c.ClientSecret) > 4096 ||
		c.ClientID == c.ClientSecret || o.isSecret(c.ClientSecret):
		return errors.New("protoflow: OIDC requires a client ID and a dedicated confidential client secret")
	case !o.serviceName(c.Service) || c.Service == c.ClientSecret:
		return errors.New("protoflow: OIDC requires a service name")
	}
	if err := o.validateScopes(c); err != nil {
		return err
	}
	return o.validateGrants(c)
}

func (o *operations) validateScopes(c OperationsOIDC) error {
	if o.identifier(c.GroupClaim) == "" || slices.Contains([]string{"aud", "iss", "azp", "sub", "nonce", "name", "email", "preferred_username", "scope"}, c.GroupClaim) {
		return errors.New("protoflow: use a provider-managed groups claim")
	}
	for _, scope := range c.Scopes {
		if o.identifier(scope) == "" || scope == "openid" || scope == "offline_access" || strings.ContainsAny(scope, "\\\"") {
			return errors.New("protoflow: specify additional OIDC scopes only, without openid or offline_access")
		}
	}
	return nil
}

func (o *operations) validPrincipal(g OperationsGrant, secret string) bool {
	if g.Subject != "" {
		return g.Group == "" && len(g.Subject) <= 255 && o.identifier(g.Subject) != "" && g.Subject != secret
	}
	return validMembership(g.Group) && !o.isSecret(g.Group) && g.Group != secret
}

func (o *operations) validGrantTopics(topics []string, secret string) bool {
	for _, topic := range topics {
		if o.identifier(topic) == "" || topic == secret || strings.Contains(topic, "*") && (topic != "*" || len(topics) != 1) {
			return false
		}
	}
	return len(topics) > 0
}

func (o *operations) validateGrants(c OperationsOIDC) error {
	matched := false
	for _, g := range c.Grants {
		if !o.serviceName(g.Service) || g.Service == c.ClientSecret || g.Role != "read" && g.Role != "replay" {
			return errors.New("protoflow: each OIDC grant requires a service, read or replay role and topic list")
		}
		if !o.validPrincipal(g, c.ClientSecret) {
			return errors.New("protoflow: use one OIDC subject or group for each grant")
		}
		if !o.validGrantTopics(g.Topics, c.ClientSecret) {
			return errors.New("protoflow: specify exact OIDC topics or a single *")
		}
		matched = matched || g.Service == c.Service
	}
	if !matched {
		return errors.New("protoflow: no OIDC grants for this service")
	}
	return nil
}

func validMembership(group string) bool {
	if group == "" || len(group) > 256 || strings.TrimSpace(group) != group {
		return false
	}
	return strings.IndexFunc(group, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

// Bound discovery, JWKS and token responses even if an upstream goes wrong.
// Never forward an authorization code or client credential on a redirect.
type issuerTransport struct{ *http.Transport }

func (t issuerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 1<<20)
	return resp, nil
}

func issuerClient(roots *x509.CertPool) *http.Client {
	if roots != nil {
		roots = roots.Clone()
	}
	base := &http.Transport{
		Proxy: http.ProxyFromEnvironment, IdleConnTimeout: 30 * time.Second,
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}
	return &http.Client{Timeout: 7 * time.Second, Transport: issuerTransport{base},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (p *operatorLogin) discover(parent context.Context) error {
	ctx, cancel := context.WithTimeout(oidc.ClientContext(parent, p.httpClient), 8*time.Second)
	defer cancel()
	issuer, err := oidc.NewProvider(ctx, p.config.Issuer)
	if err != nil {
		return errors.New("protoflow: OIDC discovery failed, check HTTPS trust, issuer and connectivity")
	}
	var meta struct {
		Keys      string   `json:"jwks_uri"`
		Methods   []string `json:"token_endpoint_auth_methods_supported"`
		PKCE      []string `json:"code_challenge_methods_supported"`
		Responses []string `json:"response_types_supported"`
	}
	endpoint := issuer.Endpoint()
	if issuer.Claims(&meta) != nil || !secureEndpoint(meta.Keys, false) || !secureEndpoint(endpoint.AuthURL, false) || !secureEndpoint(endpoint.TokenURL, false) {
		return errors.New("protoflow: OIDC requires HTTPS authorization, token and signing key endpoints")
	}
	if meta.PKCE != nil && !slices.Contains(meta.PKCE, "S256") || meta.Responses != nil && !slices.Contains(meta.Responses, "code") {
		return errors.New("protoflow: OIDC requires authorization code flow with S256 PKCE")
	}
	switch {
	case meta.Methods == nil || slices.Contains(meta.Methods, "client_secret_basic"):
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	case slices.Contains(meta.Methods, "client_secret_post"):
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	default:
		return errors.New("protoflow: configure OIDC client_secret_basic or client_secret_post")
	}
	p.oauth = oauth2.Config{
		ClientID: p.config.ClientID, ClientSecret: p.config.ClientSecret, Endpoint: endpoint,
		Scopes: append([]string{oidc.ScopeOpenID}, p.config.Scopes...), RedirectURL: p.config.Origin + operatorCallback,
	}
	p.verifier = issuer.Verifier(&oidc.Config{ClientID: p.config.ClientID})
	return nil
}

func (p *operatorLogin) exchange(ctx context.Context, code, verifier, nonce string) (string, []string, time.Time, bool) {
	ctx = oidc.ClientContext(ctx, p.httpClient)
	token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return "", nil, time.Time{}, false
	}
	raw, _ := token.Extra("id_token").(string)
	proof, err := p.verifier.Verify(ctx, raw)
	if err != nil || proof.Issuer != p.config.Issuer || proof.Nonce != nonce || len(proof.Audience) != 1 ||
		proof.AccessTokenHash != "" && proof.VerifyAccessToken(token.AccessToken) != nil {
		return "", nil, time.Time{}, false
	}
	now := time.Now()
	if !proof.Expiry.After(now) || proof.IssuedAt.Before(now.Add(-operatorLoginLife-time.Minute)) || proof.IssuedAt.After(now.Add(time.Minute)) {
		return "", nil, time.Time{}, false
	}
	groups, ok := p.memberships(proof)
	if !ok {
		return "", nil, time.Time{}, false
	}
	expiry := now.Add(operatorSessionLife)
	if proof.Expiry.Before(expiry) {
		expiry = proof.Expiry
	}
	return proof.Subject, groups, expiry, true
}

func (p *operatorLogin) memberships(token *oidc.IDToken) ([]string, bool) {
	var claims map[string]json.RawMessage
	if token.Claims(&claims) != nil {
		return nil, false
	}
	if raw, present := claims["azp"]; present {
		var client string
		if json.Unmarshal(raw, &client) != nil || client != p.config.ClientID {
			return nil, false
		}
	}
	var all []string
	if raw, ok := claims[p.config.GroupClaim]; ok {
		if json.Unmarshal(raw, &all) != nil || len(all) > 1024 {
			return nil, false
		}
	}
	// Membership of unrelated groups must not be retained in the service DB.
	var matched []string
	for _, g := range p.config.Grants {
		if g.Service == p.config.Service && g.Group != "" && slices.Contains(all, g.Group) && !slices.Contains(matched, g.Group) {
			matched = append(matched, g.Group)
		}
	}
	_, ok := p.identity(token.Subject, matched)
	return matched, ok
}

func (p *operatorLogin) identity(subject string, groups []string) (OperationsIdentity, bool) {
	if len(subject) > 255 || p.operations.identifier(subject) == "" {
		return OperationsIdentity{}, false
	}
	user := OperationsIdentity{Actor: subject, Issuer: p.config.Issuer, Service: p.config.Service, permissions: make(map[string]bool)}
	for _, g := range p.config.Grants {
		if g.Service != user.Service || g.Subject != subject && (g.Group == "" || !slices.Contains(groups, g.Group)) {
			continue
		}
		for _, topic := range g.Topics {
			if topic == "*" {
				user.readAll = true
				user.replayAll = user.replayAll || g.Role == "replay"
			} else {
				user.permissions[topic] = user.permissions[topic] || g.Role == "replay"
			}
		}
	}
	return user, user.readAll || len(user.permissions) != 0
}
