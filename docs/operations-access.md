# Operator accounts, topic permissions and audit

Use OpenID Connect (OIDC) for people who inspect queues or recover deliveries. A decision then records the issuer and exact subject of the account that confirmed it. The [shared token roles](operations.md#enable-the-console) remain available for existing tools.

| Need | Choose | Boundary |
| --- | --- | --- |
| Local demo or a single automation role | A dedicated read or replay token | A shared token identifies a role and covers the whole service |
| An on-call team with different access by topic | OIDC on the transactional PostgreSQL transport | Grant read or replay for each physical topic and service. Omit both tokens to require individual sign-in |
| Audit across API restarts | Built-in HTTP actions on a native PostgreSQL queue | Successful queue changes and audit rows commit together. SQLite and custom transports lack this audit store |
| Workers without a dashboard | `PostgresTransactions: true` and `OperationsHistory: true` | Workers write to shared Live flow. They need no operator credentials or browser listener |

## Enable sign-in

1. Give the console an HTTPS origin of its own. Serve it at `/` behind a trusted reverse proxy. Preserve the external `Host` including any non-default port. Restrict direct access to the internal listener. Disable caching and redact request headers and callback query strings in ingress logs. Keep application pages and untrusted scripts off this origin.
2. Register a confidential web client with your identity provider. For `https://ops.example.com` configure only `https://ops.example.com/api/auth/callback` as the redirect URI. Enable authorization code, S256 PKCE, a signed ID token and a client secret. Discovery must expose HTTPS endpoints. Token authentication uses `client_secret_basic` by default, or `client_secret_post` when advertised without basic.
3. Choose immutable subjects or a provider-managed array of group names in the ID token. Request any extra group scope required by the provider. Keep the client secret separate from the policy document. Never grant roles by a user-editable profile field.
4. Migrate the PostgreSQL queue and run all dashboard replicas against the same schema with identical policy, service, origin, issuer and client settings. Set the client secret through your secret manager. The example uses an in-pod TLS proxy and reads the secret from its environment.

```go
package shipping

import (
    "context"
    "os"

    "github.com/drblury/protoflow"
    "github.com/drblury/protoflow/dashboard"
)

func newService(ctx context.Context, logger protoflow.ServiceLogger) (*protoflow.Service, error) {
    return protoflow.TryNewService(&protoflow.Config{
        PubSubSystem: "postgres",
        PostgresURL:  os.Getenv("QUEUE_DATABASE_URL"),
        WebUIEnabled: true,
        HTTPBindHost: "127.0.0.1",
        WebUIPort:    8081,
    }, logger, ctx, protoflow.ServiceDependencies{
        PostgresTransactions: true,
        Dashboard: dashboard.ForService("Shipping"),
        OperationsOIDC: &protoflow.OperationsOIDC{
            Service: "shipping",
            Origin:  "https://ops.example.com",
            Issuer:  "https://id.example.com/teams",
            ClientID: "shipping-operations",
            ClientSecret: os.Getenv("OPERATIONS_CLIENT_SECRET"),
            GroupClaim: "groups",
            Scopes: []string{"groups"},
            Grants: []protoflow.OperationsGrant{
                {Service: "shipping", Group: "support", Role: "read",
                    Topics: []string{"orders", "labels"}},
                {Service: "shipping", Group: "dispatch", Role: "replay",
                    Topics: []string{"labels"}},
                {Service: "shipping", Subject: "00u17", Role: "read",
                    Topics: []string{"orders"}},
            },
        },
    })
}
```

Register handlers for the actual inputs before calling `StartContext`. For a separate API replica, also set `PublishOnly: true` and register the same inputs so the console can scope queue operations. Run consuming workers with `OperationsHistory: true` and the same [transactional queue](transactional-workers.md). The worker needs neither `OperationsOIDC` nor `WebUIEnabled`. Standalone worker history does not expose a protected operations route.

Set `OperationsOIDC.RootCAs` to a trusted `*x509.CertPool` only when a private issuer needs different roots. Discovery runs during construction and fails closed on invalid configuration or an unreachable issuer. The issuer URL must match discovery exactly. Each API replica needs outbound HTTPS access to discovery, the token endpoint and signing keys. No client secret, provider token or session cookie belongs in logs.

## Check the policy

In the example, a person in both `support` and `dispatch` can read orders and labels, but can change only labels. `00u17` alone can inspect orders. A person with no grant for `shipping` cannot sign in.

- Grants are additive. Each names one subject or group, one exact service and one role. `replay` includes read, replay, hold and release on the granted topics. The browser hides each unavailable action and the API checks again.
- Use exact physical topic names. `["*"]` grants the entire service, including future topics. Prefix patterns are rejected. Live flow matches event topics before paging. Add output topics explicitly to see publications. Queue inspection and audit are limited to authorized inputs registered on the shared subscriber.
- Service names select grants and audit records. The queue and activity window belong to the database schema. Isolate unrelated services and trust domains in separate schemas or databases with separate credentials. A shared physical topic in the same schema refers to the same queue.
- Use a service name of 1–128 visible ASCII bytes, exact OIDC subjects up to 255 visible ASCII bytes and topics up to 256 visible ASCII bytes, without spaces. The default claim is `groups`. Only matching memberships for this service enter the session. `openid` is automatic. Omit `Scopes` when the provider needs no additional scope.
- Leaving a bearer token configured permits its service-wide role alongside SSO. A supplied Authorization header takes precedence and an invalid one fails closed. For token-only audit labels set `OperationsService` explicitly. It defaults to `default`, or to the OIDC service when enabled. If both are supplied they must match.

Visit the dashboard in a private window. **Sign in with SSO** should open the configured provider and return to **Live flow**. Check **Overview**, **Dead letters**, **Interruptions** and **Audit log** with a read-only account before trying a write-capable one. In OIDC mode an anonymous `GET /api/handlers` returns `[]` and an `X-Protoflow-Login` hint of `oidc` or `oidc-token`. The dashboard shell, service title and guide text remain public. Authenticated summaries hide dependency details, unrelated routes and error strings.

## Session lifetime and revocation

The API uses the [authorization code flow with PKCE](https://datatracker.ietf.org/doc/html/rfc9700#section-2.1.1) and validates [ID tokens](https://openid.net/specs/openid-connect-core-1_0.html#IDTokenValidation) using [go-oidc](https://pkg.go.dev/github.com/coreos/go-oidc/v3/oidc) and [oauth2](https://pkg.go.dev/golang.org/x/oauth2). The issuer, signature, nonce, single audience and any authorized-party claim must match. Keep issuer, database and API clocks synchronized. The issue time can be at most six minutes old or one minute in the future. A challenge is single-use, browser-bound and expires after five minutes.

Sessions last at most **15 minutes**, capped by ID-token expiry. A random opaque handle travels only in a Secure, HttpOnly, host-only, SameSite Strict cookie. The temporary login cookie uses SameSite Lax for the callback. PostgreSQL stores digests, policy scope, subject, matched groups and expiry. It never needs a provider access or refresh token. Expired records are rejected on reads and reaped in batches during new sign-ins.

**Sign out** revokes the console session across replicas. The provider may still have its own session. An in-flight action already authorized can finish. Membership changes at the provider take effect on the next sign-in, so allow up to 15 minutes for old sessions to expire. A changed grant configuration invalidates existing sessions on replicas using the new configuration. For immediate removal, update or stop every old replica, revoke access at the issuer and delete that subject’s rows from `operations_sessions` in the affected queue schema. Check the audit log for actions already submitted.

For a custom same-origin browser, use the following protocol. The embedded dashboard does this automatically.

1. Send `POST /api/auth/start` with `X-Protoflow-Session: 1` and no body. Navigate to the returned `url`. On success the provider callback redirects to `/#stream`. A failed sign-in redirects to `/#signin-failed` without reflecting provider errors.
2. Send the session header on each authenticated fetch. Read `X-Protoflow-Binding` and `X-Protoflow-TTL` (seconds remaining) from the first protected GET. Return the binding on subsequent requests. It is required for protected writes so a new login in a different tab cannot change the actor of a pending decision.
3. Use same-origin credentials, disable caching and reject fetch redirects. Browser POSTs require an exact HTTPS `Origin`. Use a same-origin referrer policy on these fetches if the page otherwise suppresses the origin. Cross-site requests and missing [custom request headers](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html#employing-custom-request-headers-for-ajaxapi) fail. Clear local data on 401 or 403.
4. Send `POST /api/auth/logout` with the session header and an empty body. Expect 204. If the result is uncertain, check the session again and sign out before leaving the device.

## Record a decision

Inspect the delivery, check downstream side effects, then use [conditional replay](operations.md#confirm-the-reviewed-delivery) or [hold and release](operations.md#review-an-interrupted-delivery). The PostgreSQL dashboard asks for a reason before submitting. Send the exact reviewed `revision` and one `X-Protoflow-Reason` header in an API client.

| Reason code | Use when |
| --- | --- |
| `fault-fixed` | The handler or data problem was corrected |
| `dependency-restored` | The downstream service recovered |
| `duplicate-checked` | You checked for earlier side effects |
| `investigation` | Work should pause while you investigate |
| `unsafe-delivery` | Retrying now could cause harm |
| `release-approved` | The responsible team approved resuming work |

The list is closed so free text, tickets containing private data and credentials stay out of the audit log. Bearer clients that omit a reason are recorded as `unspecified`. Older bearer replay clients may omit a revision. Their audit entry has no reviewed revision. A hold or release always needs a revision. Viewing a list or cancelling a dialog is read-only. An audit entry identifies the account that submitted a decision. It does not certify that a second person approved it.

## Verify the outcome

Open **Audit log**, select the source topic and expand a decision. The API equivalent is `GET /api/audit?topic=labels&limit=25`. Omit `topic` for all authorized inputs. The page size is 1–100, default 25. Supply `before` with the last returned audit ID to page backwards. The `items` array is ordered by descending sequence ID. Concurrent transactions can commit in a different order, so refresh the first page after an ambiguous response.

Match the `service`, `topic`, `action`, `queue_id` and `revision`. Check `at`, `issuer`, `actor`, `reason` and `result`. Keep IDs as decimal strings. The issuer and subject together identify an account. With `issuer: token`, the actor is `reader` or `operator`.

- `replayed`, `held`, `hold_requested` and `released` are committed queue changes. The audit insert uses the same transaction. An insert failure rolls back the change. A replay confirms that the message returned to its queue. Use Live flow and the business system to verify the eventual effect.
- `invalid`, `denied`, `stale`, `conflict`, `gone` and `unconfirmed` describe unsuccessful or ambiguous requests. Recording them is best effort. Authentication failures and malformed requests can have no record. If the API lost its database response at commit, a success and an `unconfirmed` attempt can both appear. Check for a committed change before retrying.
- The API exposes no audit update or delete. Direct database writes, transport methods and custom handlers are outside this guarantee. Restrict database access, define retention and archive decisions separately as required. Audit rows can identify individuals. Protect them in backups and exports. The rolling Live flow window does not delete audit rows.

## Add a protected operation

Register `svc.RegisterOperation("GET", "/api/custom/reports/{topic}", handler)` before startup. Use `/api/custom/` or `/api/hatch/`. The middleware checks authentication and origin, applies a five-second request context and requires some replay permission for POST. Your handler must check every concrete topic, limit and validate its own request body, filter results before paging and commit any audit record together with the application change.

```go
actor, ok := protoflow.OperationAccess(r.Context())
topic := r.PathValue("topic")
if !ok || !actor.CanRead(topic) {
    http.Error(w, "Forbidden", http.StatusForbidden)
    return
}
// For a write, require actor.CanReplay(topic) before accessing the record.
```

## Reproduce the checks

Run `scripts/test-brokers.sh -v -run '^TestOIDC' ./internal/runtime` with Docker. The tests use a private TLS issuer, signed ID tokens and disposable PostgreSQL schemas. They exercise policy changes, invalid proofs, cross-replica logout, a failed audit insert, competing operators, lost responses and API process death after commit.

For the browser journey follow the [browser setup and macOS WebKit checks](../CONTRIBUTING.md#verify-the-operator-console) in the contributor guide. Then run `PROTOFLOW_TEST_OPERATOR_BROWSERS=chromium,firefox,webkit scripts/test-brokers.sh -v -run '^TestOIDCOperatorBrowser$' ./internal/runtime`. Restrict the engine list to those available in the launch environment and report any omissions. This signs in, checks topic scope, holds and releases a delivery, replays a dead letter, pages through the audit log and signs out. No production provider or account is required.
