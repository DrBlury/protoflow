package runtime

import (
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"google.golang.org/protobuf/proto"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
)

type handlerRegistration struct {
	Name                string
	ConsumeQueue        string
	Subscriber          message.Subscriber
	PublishQueue        string
	Publisher           message.Publisher
	Handler             message.HandlerFunc
	consumeMessageType  proto.Message
	checkInput          func([]byte) error
	skipProtoValidation bool
	workflowClock       bool
	routes              *Routes
	cloud               *CloudEventsHandlerRegistration
}

// MessageHandlerRegistration wires a raw Watermill handler without typed helpers.
type MessageHandlerRegistration struct {
	Name         string
	ConsumeQueue string
	PublishQueue string
	Handler      message.HandlerFunc
	Subscriber   message.Subscriber
	Publisher    message.Publisher
}

// RegisterMessageHandler attaches the provided handler to the service router.
func RegisterMessageHandler(svc *Service, cfg MessageHandlerRegistration) error {
	return registerMessageHandler(svc, cfg, nil)
}

func RegisterMessageRoutes(svc *Service, routes Routes, cfg MessageHandlerRegistration) error {
	return registerMessageHandler(svc, cfg, &routes)
}

func registerMessageHandler(svc *Service, cfg MessageHandlerRegistration, routes *Routes) error {
	if svc == nil {
		return errspkg.ErrServiceRequired
	}

	return svc.registerHandler(handlerRegistration{
		Name:         cfg.Name,
		ConsumeQueue: cfg.ConsumeQueue,
		PublishQueue: cfg.PublishQueue,
		Subscriber:   cfg.Subscriber,
		Publisher:    cfg.Publisher,
		Handler:      cfg.Handler,
		routes:       routes,
	})
}

func (s *Service) registerHandler(cfg handlerRegistration) error {
	if cfg.Handler == nil && cfg.cloud == nil {
		return errspkg.ErrHandlerRequired
	}
	if cfg.routes != nil {
		if err := cfg.prepareRoutes(); err != nil {
			return err
		}
	}
	if cfg.ConsumeQueue == "" {
		return errspkg.ErrConsumeQueueRequired
	}
	if err := s.checkSubscriptionInputs(cfg); err != nil {
		return err
	}
	if err := s.bindTransport(&cfg); err != nil {
		return err
	}
	cfg.Publisher = s.operations.wrapPublisher(cfg.Publisher)
	if cfg.consumeMessageType != nil && cfg.Name == "" {
		cfg.Name = fmt.Sprintf("%T-Handler", cfg.consumeMessageType)
	}
	if cfg.Name == "" {
		return errspkg.ErrHandlerNameRequired
	}

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if err := s.registrationError(); err != nil {
		return err
	}
	if err := s.checkRouteCycle(cfg); err != nil {
		return err
	}
	if cfg.routes != nil {
		return s.addRoutes(cfg)
	}
	return s.addHandler(cfg)
}

func (s *Service) bindTransport(cfg *handlerRegistration) error {
	if s.inbox != nil && (cfg.Subscriber != nil || cfg.Publisher != nil) {
		return fmt.Errorf("protoflow: transactional handlers must use the service transport")
	}
	if cfg.Subscriber == nil {
		cfg.Subscriber = s.subscriber
		if s.subscriber != nil && (s.closeSubscriber != nil || s.closePublisher != nil) {
			cfg.Subscriber = ownedSubscriber{s.subscriber, s.closeSubscriber}
		}
	}
	if cfg.Publisher == nil {
		cfg.Publisher = s.publisher
		if s.closePublisher != nil {
			cfg.Publisher = ownedPublisher{s.publisher}
		}
	}
	if cfg.Subscriber == nil {
		return errspkg.ErrSubscriberRequired
	}
	if cfg.Publisher == nil && (cfg.PublishQueue != "" || cfg.routes != nil && len(cfg.routes.Outputs) > 0) {
		return errspkg.ErrPublisherRequired
	}
	return nil
}

func (s *Service) addHandler(cfg handlerRegistration) error {
	stats := newHandlerStats(cfg.Name, cfg.ConsumeQueue, cfg.PublishQueue, s.getResourceTracker())
	info := &HandlerInfo{
		Name:         cfg.Name,
		ConsumeQueue: cfg.ConsumeQueue,
		PublishQueue: cfg.PublishQueue,
		Stats:        stats,
	}
	if cfg.routes != nil {
		s.bindRoutes(&cfg, info)
	}

	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()
	for _, registered := range s.handlers {
		if registered.Name == cfg.Name {
			return fmt.Errorf("protoflow: handler %q already registered", cfg.Name)
		}
	}
	s.registerHandlerSchema(cfg)
	if cfg.checkInput != nil {
		if s.inputChecks == nil {
			s.inputChecks = make(map[string][]func([]byte) error)
		}
		topic := s.sourceTopic(cfg.ConsumeQueue)
		s.inputChecks[topic] = append(s.inputChecks[topic], cfg.checkInput)
	}
	s.handlers = append(s.handlers, info)

	if s.publishOnly {
		s.registerSubscription(cfg)
		return nil
	}
	if s.inbox != nil {
		cfg.Handler = s.transactional(cfg)
	}
	cfg.Handler = wrapHandlerWithStats(cfg.Handler, stats, s.getErrorClassifier())

	s.router.AddHandler(
		cfg.Name,
		cfg.ConsumeQueue,
		s.registerSubscription(cfg),
		cfg.PublishQueue,
		cfg.Publisher,
		cfg.Handler,
	)

	return nil
}

func (s *Service) registerHandlerSchema(cfg handlerRegistration) {
	if cfg.consumeMessageType == nil && !cfg.skipProtoValidation {
		return
	}
	s.protoRegistryMu.Lock()
	defer s.protoRegistryMu.Unlock()
	if s.handlerPrototypes == nil {
		s.handlerPrototypes = make(map[string]func() proto.Message)
	}
	if cfg.skipProtoValidation {
		s.handlerPrototypes[cfg.Name] = nil
		return
	}
	msg := cfg.consumeMessageType
	factory := func() proto.Message { return msg.ProtoReflect().New().Interface() }
	s.handlerPrototypes[cfg.Name] = factory
	s.protoRegistry[fmt.Sprintf("%T", msg)] = factory
}

// validationSchema selects the receiver's registered protobuf type even if
// a remote producer omitted its Go type name or encoded JSON directly.
func (s *Service) validationSchema(msg *message.Message) (string, func() proto.Message) {
	s.protoRegistryMu.RLock()
	defer s.protoRegistryMu.RUnlock()
	eventType := msg.Metadata.Get(handlerpkg.MetadataKeyEventSchema)
	if factory, typed := s.handlerPrototypes[message.HandlerNameFromCtx(msg.Context())]; typed {
		if factory == nil {
			return "", nil
		}
		return eventType, factory
	}
	return eventType, s.protoRegistry[eventType]
}

// RegisterProtoMessage exposes a proto message type for validation without registering a handler.
func (s *Service) RegisterProtoMessage(msg proto.Message) {
	s.registerProtoType(msg)
}

func (s *Service) registerProtoType(msg proto.Message) {
	if msg == nil {
		return
	}

	typeName := fmt.Sprintf("%T", msg)

	s.protoRegistryMu.Lock()
	s.protoRegistry[typeName] = func() proto.Message {
		return msg.ProtoReflect().New().Interface()
	}
	s.protoRegistryMu.Unlock()
}

func wrapHandlerWithStats(handler message.HandlerFunc, stats *HandlerStats, classifier ErrorClassifier) message.HandlerFunc {
	return func(msg *message.Message) (out []*message.Message, err error) {
		invocation := stats.onMessageStart(msg)
		start := time.Now()
		defer func() {
			if value := recover(); value != nil {
				stats.onMessageFinish(invocation, time.Since(start), fmt.Errorf("handler panicked"), classifier)
				panic(value)
			}
			stats.onMessageFinish(invocation, time.Since(start), err, classifier)
		}()
		return handler(msg)
	}
}
