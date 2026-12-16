package runtime

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ThreeDotsLabs/watermill/message"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
)

// Routes describes independent subscriptions and ordered output topics.
// Each input invokes the same handler. It does not wait for the other inputs.
type Routes struct {
	Inputs  []string
	Outputs []string
}

func RegisterCloudEventsRoutes(s *Service, routes Routes, cfg CloudEventsHandlerRegistration) error {
	if s == nil {
		return errspkg.ErrServiceRequired
	}
	if cfg.Handler == nil {
		return errspkg.ErrHandlerRequired
	}
	return s.registerHandler(handlerRegistration{
		Name: cfg.Name, ConsumeQueue: cfg.EventType, routes: &routes, cloud: &cfg,
		skipProtoValidation: true,
	})
}

func (cfg *handlerRegistration) prepareRoutes() error {
	if cfg.ConsumeQueue != "" || cfg.PublishQueue != "" {
		return errors.New("protoflow: use Routes without ConsumeQueue, PublishQueue or EventType")
	}
	r := cfg.routes
	if len(r.Inputs) == 0 {
		return errspkg.ErrConsumeQueueRequired
	}
	seen := make(map[string]bool)
	for _, topics := range [][]string{r.Inputs, r.Outputs} {
		for _, topic := range topics {
			if topic == "" || strings.TrimSpace(topic) != topic || strings.ContainsAny(topic, "\x00\r\n") {
				return errors.New("protoflow: route topics must be nonempty without surrounding whitespace or line breaks")
			}
			if seen[topic] {
				return fmt.Errorf("protoflow: duplicate or looping route topic %q", topic)
			}
			seen[topic] = true
		}
	}
	r.Inputs = slices.Clone(r.Inputs)
	r.Outputs = slices.Clone(r.Outputs)
	cfg.ConsumeQueue = r.Inputs[0]
	// Each Watermill subscription closes its own components. Share explicit
	// raw transports without closing the same instance once per input.
	if len(r.Inputs) > 1 {
		cfg.shareComponents(len(r.Inputs))
	}
	return nil
}

func (cfg *handlerRegistration) shareComponents(n int) {
	sub, pub := cfg.Subscriber, cfg.Publisher
	var closeSub func() error
	if sub != nil {
		closeSub = sync.OnceValue(sub.Close)
		cfg.Subscriber = sharedRouteSubscriber{sub, closeSub}
	}
	if pub != nil {
		closePub := pub.Close
		if reflect.ValueOf(sub) == reflect.ValueOf(pub) {
			closePub = closeSub
		}
		shared := &sharedRoutePublisher{Publisher: pub, close: closePub}
		shared.count.Store(int64(n))
		cfg.Publisher = shared
	}
}

type sharedRouteSubscriber struct {
	message.Subscriber
	close func() error
}

func (sub sharedRouteSubscriber) Close() error { return sub.close() }

type sharedRoutePublisher struct {
	message.Publisher
	count atomic.Int64
	close func() error
}

func (pub *sharedRoutePublisher) Close() error {
	if pub.count.Add(-1) == 0 {
		return pub.close()
	}
	return nil
}

func (cfg handlerRegistration) destinations() []string {
	if cfg.routes != nil {
		return cfg.routes.Outputs
	}
	if cfg.PublishQueue != "" {
		return []string{cfg.PublishQueue}
	}
	return nil
}

func (s *Service) routedSubscription(sub *subscription) bool {
	return sub.routed || s.sourceTopic(sub.topic) != sub.topic
}

func (s *Service) routeInputs(cfg handlerRegistration) []string {
	inputs := []string{cfg.ConsumeQueue}
	if cfg.routes != nil {
		inputs = slices.Clone(cfg.routes.Inputs)
	}
	for i := range inputs {
		inputs[i] = s.sourceTopic(inputs[i])
	}
	return inputs
}

// Check every destination against all previously declared paths while the
// lifecycle lock is held. An old single-topic registration may complete a
// routed cycle. Preserve the legacy behavior of entirely single-topic graphs.
func (s *Service) checkRouteCycle(cfg handlerRegistration) error {
	outputs := cfg.destinations()
	routed := cfg.routes != nil || s.sourceTopic(cfg.ConsumeQueue) != cfg.ConsumeQueue
	if len(outputs) == 0 || !routed && !slices.ContainsFunc(s.subscriptions, s.routedSubscription) {
		return nil
	}
	inputs := s.routeInputs(cfg)
	graph := make(map[string][]*subscription)
	for _, sub := range s.subscriptions {
		key := s.sourceTopic(sub.topic)
		graph[key] = append(graph[key], sub)
	}
	type step struct {
		topic  string
		routed bool
	}
	queue := make([]step, 0, len(outputs))
	for _, topic := range outputs {
		queue = append(queue, step{topic, routed})
	}
	seen := map[step]bool{}
	for i := 0; i < len(queue); i++ {
		at := queue[i]
		if seen[at] {
			continue
		}
		seen[at] = true
		if at.routed && slices.Contains(inputs, at.topic) {
			return fmt.Errorf("protoflow: route would create a message loop through %q", at.topic)
		}
		for _, sub := range graph[at.topic] {
			for _, destination := range sub.outputs {
				queue = append(queue, step{destination, at.routed || s.routedSubscription(sub)})
			}
		}
	}
	return nil
}

func (cfg handlerRegistration) routeName(input string) string {
	if len(cfg.routes.Inputs) == 1 {
		return cfg.Name
	}
	return cfg.Name + "@" + input
}

// lifecycleMu excludes concurrent registrations and startup. Check every
// physical handler name before mutating the router, including later inputs.
func (s *Service) addRoutes(cfg handlerRegistration) error {
	names := make(map[string]bool, len(cfg.routes.Inputs))
	for _, input := range cfg.routes.Inputs {
		names[cfg.routeName(input)] = true
	}
	for _, h := range s.handlers {
		if names[h.Name] {
			return fmt.Errorf("protoflow: handler %q already registered", h.Name)
		}
	}
	for _, input := range cfg.routes.Inputs {
		branch := cfg
		branch.ConsumeQueue = input
		branch.Name = cfg.routeName(input)
		if err := s.addHandler(branch); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) bindRoutes(cfg *handlerRegistration, info *HandlerInfo) {
	outputs := cfg.routes.Outputs
	info.PublishQueue = strings.Join(outputs, ", ")
	for _, topic := range outputs {
		info.Stats.addDependency("publisher:" + topic)
	}
	pub := &routePublisher{Publisher: cfg.Publisher, topics: outputs, stats: info.Stats}
	if cfg.cloud != nil {
		cloud := *cfg.cloud
		cloud.EventType = cfg.ConsumeQueue
		cfg.Handler = s.wrapCloudEventsOutput(cloud, pub.forwardEvent)
	} else {
		cfg.Handler = pub.forward(cfg.Handler)
	}
	if len(outputs) > 0 {
		cfg.Publisher = pub
	}
}
