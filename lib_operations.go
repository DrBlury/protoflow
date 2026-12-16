package protoflow

import (
	"context"

	runtimepkg "github.com/drblury/protoflow/internal/runtime"
)

type (
	// OperationsOIDC configures OpenID Connect for a PostgreSQL-backed console.
	OperationsOIDC = runtimepkg.OperationsOIDC
	// OperationsGrant assigns one service and topic scope to a subject or group.
	OperationsGrant = runtimepkg.OperationsGrant
	// OperationsIdentity is the authenticated operator on a protected route.
	OperationsIdentity = runtimepkg.OperationsIdentity
)

// OperationAccess returns the actor for a handler registered via RegisterOperation.
// Explicitly check CanRead or CanReplay for every topic the handler touches.
func OperationAccess(ctx context.Context) (OperationsIdentity, bool) {
	return runtimepkg.OperationAccess(ctx)
}
