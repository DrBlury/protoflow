package runtime

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/drblury/protoflow/transport/postgres"
)

// OperationsOIDC configures the confidential authorization code flow. Issuer
// and Origin must be HTTPS URLs. Origin is the exact public console origin.
// Grant only trusted, provider-managed memberships from a signed ID token.
type OperationsOIDC struct {
	Service      string            `json:"service"`
	Origin       string            `json:"origin"`
	Issuer       string            `json:"issuer"`
	ClientID     string            `json:"client_id"`
	ClientSecret string            `json:"-" yaml:"-"`
	GroupClaim   string            `json:"group_claim,omitempty"`
	Scopes       []string          `json:"scopes,omitempty"`
	Grants       []OperationsGrant `json:"grants"`
	// RootCAs optionally replaces system roots for the issuer's HTTPS client.
	RootCAs *x509.CertPool `json:"-" yaml:"-"`
}

// OperationsGrant selects exactly one subject or group. Role is "read" or
// "replay". Topics names exact queues or a single "*" for the entire service.
type OperationsGrant struct {
	Service string   `json:"service"`
	Subject string   `json:"subject,omitempty"`
	Group   string   `json:"group,omitempty"`
	Role    string   `json:"role"`
	Topics  []string `json:"topics"`
}

// OperationsIdentity holds a trusted actor. Identify a person by issuer and
// subject together. For shared tokens the actor denotes a role, not a person.
type OperationsIdentity struct {
	token              bool
	binding            string
	expires            time.Time
	Actor              string
	Issuer             string
	Service            string
	readAll, replayAll bool
	permissions        map[string]bool
}

// CanRead checks the exact physical topic, including for custom operations.
func (i OperationsIdentity) CanRead(topic string) bool {
	_, granted := i.permissions[topic]
	return topic != "" && (i.readAll || granted)
}

// CanReplay checks write access. A read grant never implies replay access.
func (i OperationsIdentity) CanReplay(topic string) bool {
	return topic != "" && (i.replayAll || i.permissions[topic])
}

func (i OperationsIdentity) allowWrites() bool {
	if i.replayAll {
		return true
	}
	for _, write := range i.permissions {
		if write {
			return true
		}
	}
	return false
}

type operationsKey struct{}

// OperationAccess returns the identity validated by the HTTP middleware.
func OperationAccess(ctx context.Context) (OperationsIdentity, bool) {
	actor, ok := ctx.Value(operationsKey{}).(OperationsIdentity)
	return actor, ok
}

func operationReadable(ctx context.Context, topic string) bool {
	actor, ok := OperationAccess(ctx)
	return ok && actor.CanRead(topic)
}
func operationWritable(ctx context.Context, topic string) bool {
	actor, ok := OperationAccess(ctx)
	return ok && actor.CanReplay(topic)
}
func operationTopics(ctx context.Context, topics []string) []string {
	actor, _ := OperationAccess(ctx)
	result := make([]string, 0, len(topics))
	for _, topic := range topics {
		if actor.CanRead(topic) {
			result = append(result, topic)
		}
	}
	return result
}

func (s *Service) writableTopics(ctx context.Context) []string {
	user, _ := OperationAccess(ctx)
	result := []string{}
	for _, topic := range s.dlqTopics() {
		if user.CanReplay(topic) {
			result = append(result, topic)
		}
	}
	return result
}

func (o *operations) publicIdentity(ctx context.Context) map[string]any {
	user, _ := OperationAccess(ctx)
	return map[string]any{"actor": user.Actor, "issuer": user.Issuer, "service": user.Service, "session": !user.token}
}

func (o *operations) authenticate(r *http.Request) (OperationsIdentity, int) {
	headers := r.Header.Values("Authorization")
	if len(headers) == 0 && o.oidc != nil {
		return o.oidc.authenticate(r)
	}
	if len(headers) == 1 {
		scheme, token, _ := strings.Cut(headers[0], " ")
		if ok, write := o.access(token); ok && strings.EqualFold(scheme, "Bearer") {
			name := "reader"
			if write {
				name = "operator"
			}
			return OperationsIdentity{Actor: name, Issuer: "token", Service: o.service, readAll: true, replayAll: write, token: true}, http.StatusOK
		}
	}
	return OperationsIdentity{}, http.StatusUnauthorized
}

func (o *operations) enabled() bool {
	return o != nil && (o.tokens || o.oidc != nil)
}

func (s *Service) operationsRequested(deps ServiceDependencies) bool {
	return s.Conf.OperationsToken != "" || s.Conf.OperationsReadToken != "" || deps.OperationsOIDC != nil || deps.OperationsHistory
}

func (o *operations) serviceName(value string) bool {
	return value != "*" && len(value) <= 128 && o.identifier(value) != ""
}

func (s *Service) configureOperations(ctx context.Context, deps ServiceDependencies) error {
	if deps.OperationsHistory && s.queue == nil {
		return errors.New("protoflow: operations history requires PostgreSQL transactions")
	}
	config := deps.OperationsOIDC
	if config != nil && (!s.Conf.WebUIEnabled || s.queue == nil) {
		return errors.New("protoflow: OIDC requires a web listener and PostgreSQL transactions")
	}
	if !s.operationsRequested(deps) {
		return nil
	}
	o := newOperations(s.Conf.OperationsToken, s.Conf.OperationsReadToken, s.subscriber)
	o.service = deps.OperationsService
	if config != nil {
		if o.service != "" && config.Service != o.service {
			return errors.New("protoflow: OIDC and audit service names must match")
		}
		login, err := o.configureLogin(ctx, config, s.queue)
		if err != nil {
			return err
		}
		o.oidc = login
		o.service = config.Service
	}
	if o.service == "" {
		o.service = "default"
	}
	if !o.serviceName(o.service) {
		return errors.New("protoflow: invalid operations service name")
	}
	o.instance = o.identifier(deps.Instance)
	o.history = s.queue
	o.audit, _ = s.subscriber.(*postgres.Transport)
	s.operations = o
	return nil
}

// RegisterOperation adds a protected GET or POST under /api/custom/ or
// /api/hatch/ before Start. Write routes require a replay-capable identity.
// Call OperationAccess and authorize each topic, validate request data and
// commit any audit records alongside application writes in the handler.
func (s *Service) RegisterOperation(method, pattern string, handler http.HandlerFunc) (err error) {
	if s == nil || s.Conf == nil || !s.Conf.WebUIEnabled || !s.operations.enabled() {
		return errors.New("protoflow: enable the operations API before adding routes")
	}
	if handler == nil || method != http.MethodGet && method != http.MethodPost ||
		!strings.HasPrefix(pattern, "/api/custom/") && !strings.HasPrefix(pattern, "/api/hatch/") {
		return errors.New("protoflow: operation requires GET or POST and a custom operations path")
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if err = s.registrationError(); err != nil {
		return err
	}
	defer func() {
		if recover() != nil {
			err = errors.New("protoflow: invalid or conflicting operations route")
		}
	}()
	port := s.Conf.WebUIPort
	if port == 0 {
		port = 8081
	}
	s.RegisterHTTPHandler(port, method+" "+pattern, s.operations.protect(method, func(w http.ResponseWriter, r *http.Request, write bool) {
		if method == http.MethodPost && !write {
			operationError(w, http.StatusForbidden)
			return
		}
		handler(w, r)
	}))
	return nil
}
