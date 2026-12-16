package runtime

import (
	"errors"

	"github.com/drblury/protoflow/transport/postgres"
)

// Physical subscription names are for workers and operators. Typed checks
// and cycle detection treat all named subscriptions as branches of the same
// logical input. Subscribers on other transports keep their original names.
func (s *Service) sourceTopic(queue string) string {
	if s.queue != nil {
		if topic, _, ok := postgres.SplitSubscriptionTopic(queue); ok {
			return topic
		}
	}
	return queue
}

func (s *Service) checkSubscriptionInputs(cfg handlerRegistration) error {
	if s.queue == nil {
		return nil
	}
	inputs := []string{cfg.ConsumeQueue}
	if cfg.routes != nil {
		inputs = cfg.routes.Inputs
	}
	for _, topic := range inputs {
		if !cfg.workflowClock && postgres.IsClockTopic(topic) {
			return errors.New("protoflow: pf.clock. is reserved for workflow deadlines")
		}
		if s.namedSources[topic] {
			return errors.New("protoflow: choose a declared subscription queue instead of its source as an input")
		}
	}
	return nil
}
