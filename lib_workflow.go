package protoflow

import "github.com/drblury/protoflow/transport/postgres"

// Register the service clock with svc.RegisterWorkflows before startup.
type (
	Workflows      = postgres.Workflows
	Timer          = postgres.Timer
	JoinPlan       = postgres.JoinPlan
	JoinResult     = postgres.JoinResult
	WorkflowStatus = postgres.WorkflowStatus
)

var (
	ErrWorkflowMissing  = postgres.ErrWorkflowMissing
	ErrWorkflowStale    = postgres.ErrWorkflowStale
	ErrWorkflowConflict = postgres.ErrWorkflowConflict
)
