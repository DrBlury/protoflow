package runtime

import (
	"errors"

	"github.com/drblury/protoflow/transport/postgres"
)

// RegisterWorkflows enables durable joins and timers. Use a stable scope
// shared by all replicas. Call before StartContext, including on publish-only
// replicas. Only workers claim scheduled wakeups.
func (s *Service) RegisterWorkflows(scope string) (*postgres.Workflows, error) {
	if !s.PostgresTransactionsEnabled() {
		return nil, errors.New("protoflow: workflows require PostgreSQL transactions")
	}
	topic, err := postgres.ClockTopic(scope)
	if err != nil {
		return nil, err
	}
	workflows, tick, err := s.inbox.Workflows(scope, s.Publish)
	if err != nil {
		return nil, err
	}
	if err = s.registerHandler(handlerRegistration{Name: "protoflow-clock-" + scope, ConsumeQueue: topic, Handler: tick, workflowClock: true}); err != nil {
		return nil, err
	}
	return workflows, nil
}
