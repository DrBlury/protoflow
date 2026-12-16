package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/drblury/protoflow/transport/postgres"

	"github.com/ThreeDotsLabs/watermill/message"

	"google.golang.org/protobuf/proto"

	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	loggingpkg "github.com/drblury/protoflow/internal/runtime/logging"
	transportpkg "github.com/drblury/protoflow/internal/runtime/transport"
)

var routerRun = func(router *message.Router, ctx context.Context) error {
	return router.Run(ctx)
}

// ProtoValidator validates unmarshalled payloads. Implementations typically
// forward to protovalidate or a custom struct validator.
type ProtoValidator interface {
	Validate(value any) error
}

// OutboxStore persists processed messages so they can be forwarded reliably.
type OutboxStore interface {
	StoreOutgoingMessage(ctx context.Context, eventType, uuid, payload string) error
}

// ServiceDependencies holds the optional collaborators that the Service can use.
// Leave fields nil to skip the related middleware.
type ServiceDependencies struct {
	// PostgresTransactions requires a single native PostgreSQL queue. Handlers
	// get a transactional SQL executor through postgres.Tx(ctx). Returned
	// messages and inbox completion commit with SQL writes through that executor.
	PostgresTransactions bool
	// PostgresSubscriptions declares durable subscribers before intake.
	// The names are additive. Publish to the key and consume SubscriptionTopic(key,name).
	PostgresSubscriptions map[string][]string
	// PublishOnly registers contracts and queues for checks and operations but
	// starts no consumers. Run a separate worker deployment against the same DB.
	PublishOnly bool
	// Instance is a non-secret replica label for the protected event timeline.
	Instance string
	// OperationsOIDC enables browser sign-in with scoped operations roles.
	// It requires WebUIEnabled and a transactional PostgreSQL transport.
	OperationsOIDC *OperationsOIDC
	// OperationsService labels the audit trail for token clients. It defaults
	// to the OIDC service name or "default" for token-only services.
	OperationsService string
	// OperationsHistory records shared transactional activity on a worker
	// without giving it any operations credentials or exposing a listener.
	OperationsHistory bool
	// Dashboard optionally serves GET / on the WebUI listener. The page is public.
	Dashboard                 http.Handler
	Outbox                    OutboxStore
	Validator                 ProtoValidator
	Middlewares               []MiddlewareRegistration // Appended after the default middleware chain.
	DisableDefaultMiddlewares bool                     // Skips registering the default middleware chain when true.
	TransportFactory          transportpkg.Factory
	ErrorClassifier           ErrorClassifier
}

// Service wires a Watermill router, publisher, subscriber, and middleware chain.
type Service struct {
	queue       *postgres.Transport
	inbox       *postgres.Inbox
	publishOnly bool
	draining    atomic.Bool
	Conf        *configpkg.Config
	Logger      loggingpkg.ServiceLogger

	publisher  message.Publisher
	subscriber message.Subscriber
	router     *message.Router

	validator ProtoValidator
	outbox    OutboxStore

	protoRegistry map[string]func() proto.Message
	// A nil factory denotes a JSON or CloudEvents handler. An absent key
	// keeps the metadata-based lookup for raw Watermill handlers.
	handlerPrototypes map[string]func() proto.Message
	protoRegistryMu   sync.RWMutex

	namedSources   map[string]bool
	subscriptions  []*subscription
	subscriptionWG sync.WaitGroup

	handlers []*HandlerInfo
	// Typed inputs by physical topic, protected by handlersMu. The decoders
	// are immutable after registration and run without the registry lock.
	inputChecks map[string][]func([]byte) error
	handlersMu  sync.RWMutex

	httpServers                     map[int]*http.ServeMux
	runningServers                  []*http.Server
	httpServersMu                   sync.Mutex
	lifecycleMu                     sync.Mutex
	stoppedCh                       chan struct{}
	stopCause                       error
	httpCtx                         context.Context
	httpCancel                      context.CancelFunc
	webUIOnce                       sync.Once
	webUIErr                        error
	dashboard                       http.Handler
	operations                      *operations
	stopped                         bool
	closePublisher, closeSubscriber func() error

	errorClassifier ErrorClassifier
	resourceTracker *resourceTracker
}

// NewService constructs a Service for the supplied configuration. Register handlers
// on the returned Service before calling Start.
// Panics if configuration is invalid or transport cannot be built.
// Use TryNewService for error-returning variant.
func NewService(conf *configpkg.Config, log loggingpkg.ServiceLogger, ctx context.Context, deps ServiceDependencies) *Service {
	svc, err := TryNewService(conf, log, ctx, deps)
	if err != nil {
		panic(err)
	}
	return svc
}

// TryNewService constructs a Service for the supplied configuration.
// Returns an error instead of panicking if configuration is invalid or transport cannot be built.
func TryNewService(conf *configpkg.Config, log loggingpkg.ServiceLogger, ctx context.Context, deps ServiceDependencies) (*Service, error) {
	if conf == nil {
		return nil, errspkg.ErrConfigRequired
	}
	if log == nil {
		return nil, errspkg.ErrLoggerRequired
	}

	// Validate configuration before proceeding
	if err := conf.Validate(); err != nil {
		return nil, errspkg.NewConfigValidationError(err)
	}

	wmLogger := loggingpkg.NewWatermillAdapter(log)
	log.Info("Creating event service",
		loggingpkg.LogFields{
			"pubsub_system":     conf.GetPubSubSystem(),
			"metrics_enabled":   conf.MetricsEnabled,
			"dashboard_enabled": conf.WebUIEnabled,
		})

	s := &Service{
		Conf:            conf,
		Logger:          log,
		validator:       deps.Validator,
		dashboard:       deps.Dashboard,
		outbox:          deps.Outbox,
		protoRegistry:   make(map[string]func() proto.Message),
		resourceTracker: newResourceTracker(),
	}

	if deps.ErrorClassifier != nil {
		s.errorClassifier = deps.ErrorClassifier
	} else {
		s.errorClassifier = defaultErrorClassifier
	}

	factory := deps.TransportFactory
	if factory == nil {
		factory = transportpkg.DefaultFactory()
	}
	transport, err := factory.Build(ctx, conf, wmLogger)
	if err != nil {
		return nil, fmt.Errorf("failed to build transport: %w", err)
	}

	s.ownTransport(transport)
	if err = s.configureInbox(ctx, deps); err != nil {
		return nil, errors.Join(err, s.releaseTransport())
	}

	router, err := message.NewRouter(message.RouterConfig{}, wmLogger)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("failed to create router: %w", err), s.releaseTransport())
	}

	s.router = router
	if err = s.registerConfiguredMiddlewares(ctx, deps); err != nil {
		return nil, errors.Join(err, s.releaseTransport())
	}

	return s, nil
}

// Running closes after the router has subscribed its handlers. Also wait on
// the result of Start, which can fail before the service becomes ready.
func (s *Service) Running() <-chan struct{} { return s.router.Running() }

// Start binds the registered HTTP listeners and runs the router until the
// context is cancelled, Stop is called, or the process receives SIGINT/SIGTERM.
// A service can be started once. Start waits for shutdown before returning.
func (s *Service) Start(parent context.Context) error {
	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return s.StartContext(ctx)
}

// StartContext runs the service without registering process signal handlers.
// Hosts that coordinate HTTP and worker shutdown can drain the HTTP server
// before cancelling parent or calling Stop. Like Start, it blocks until all
// handlers finish and transport resources have been released.
func (s *Service) StartContext(parent context.Context) (result error) {
	ctx, fail := context.WithCancelCause(parent)
	cancel := func() { fail(nil) }
	defer cancel()
	s.lifecycleMu.Lock()
	if err := s.registrationError(); err != nil {
		s.lifecycleMu.Unlock()
		return err
	}
	s.httpCtx, s.httpCancel = ctx, cancel
	s.lifecycleMu.Unlock()
	defer func() {
		cause := context.Cause(ctx)
		if cause != nil && cause != context.Canceled && cause != context.DeadlineExceeded && !errors.Is(result, cause) {
			result = errors.Join(result, cause)
		}
		s.stop(result)
		s.subscriptionWG.Wait()
		result = errors.Join(result, s.releaseTransport())
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.StartWebUIServer()
	if s.webUIErr != nil {
		return s.webUIErr
	}
	if err := s.startHTTPServers(ctx, fail); err != nil {
		return err
	}
	if err := s.openSubscriptions(ctx, fail); err != nil {
		return err
	}
	return s.runRouter(ctx)
}

// An empty Watermill router never sees a subscriber exit. Explicitly close
// it on cancellation, but only once initialization has finished. A failed
// subscription or plugin must also release the watcher.
func (s *Service) runRouter(ctx context.Context) error {
	returned := make(chan struct{})
	watcher := make(chan error, 1)
	go func() {
		select {
		case <-s.Running():
			select {
			case <-ctx.Done():
				watcher <- s.router.Close()
				return
			case <-returned:
			}
		case <-returned:
		}
		watcher <- nil
	}()
	err := routerRun(s.router, ctx)
	close(returned)
	return errors.Join(err, <-watcher)
}

// Stop requests router shutdown and stops the HTTP listeners. It is safe to
// call concurrently. Wait for Start to return before releasing dependencies.
// If Start was never called, Stop releases the transport and prevents startup.
func (s *Service) Stop() {
	s.stop(nil)
}

func (s *Service) stop(cause error) {
	s.lifecycleMu.Lock()
	cancel := s.httpCancel
	if !s.stopped {
		s.stopped = true
		s.stopCause = cause
		if s.stoppedCh != nil {
			close(s.stoppedCh)
		}
	}
	s.lifecycleMu.Unlock()
	if cancel != nil {
		cancel()
	} else if err := s.releaseTransport(); err != nil {
		s.Logger.Error("Failed to close unused transport", err, nil)
	}
	s.stopHTTPServers()
}

func (s *Service) registerConfiguredMiddlewares(ctx context.Context, deps ServiceDependencies) error {
	if err := s.configureOperations(ctx, deps); err != nil {
		return err
	}
	if s.operations != nil {
		s.router.AddMiddleware(s.operations.observe)
	}
	var defaults []MiddlewareRegistration
	if !deps.DisableDefaultMiddlewares {
		defaults = DefaultMiddlewares()
	}
	registrations := make([]MiddlewareRegistration, 0, len(defaults)+len(deps.Middlewares))
	registrations = append(registrations, defaults...)
	registrations = append(registrations, deps.Middlewares...)

	for _, reg := range registrations {
		if err := s.RegisterMiddleware(reg); err != nil {
			name := reg.Name
			if name == "" {
				name = "anonymous_middleware"
			}
			return fmt.Errorf("failed to register middleware %s: %w", name, err)
		}
	}
	return nil
}

func (s *Service) getErrorClassifier() ErrorClassifier {
	if s.errorClassifier == nil {
		return defaultErrorClassifier
	}
	return s.errorClassifier
}

func (s *Service) getResourceTracker() *resourceTracker {
	if s.resourceTracker == nil {
		s.resourceTracker = newResourceTracker()
	}
	return s.resourceTracker
}

func (s *Service) publishError(ctx context.Context, topic string) error {
	if s == nil {
		return errspkg.ErrServiceRequired
	}
	if s.publisher == nil {
		return errspkg.ErrPublisherRequired
	}
	if topic == "" {
		return errspkg.ErrTopicRequired
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.stoppedError()
}

// Publish sends a raw Watermill message to the specified topic.
// Use PublishProto for type-safe proto message publishing.
func (s *Service) Publish(ctx context.Context, topic string, msgs ...*message.Message) error {
	if err := s.publishError(ctx, topic); err != nil {
		return err
	}
	for _, msg := range msgs {
		if msg == nil {
			return errors.New("protoflow: cannot publish a nil message")
		}
	}
	for _, msg := range msgs {
		attachPublishContext(ctx, msg)
	}
	if s.queue != nil {
		return s.enqueue(ctx, topic, msgs)
	}
	if ctx != nil {
		if _, ok := postgres.Tx(ctx); ok {
			return errors.New("protoflow: cannot publish an inbox transaction through a nontransactional service")
		}
	}
	return s.operations.wrapPublisher(s.publisher).Publish(topic, msgs...)
}

func (s *Service) RegisterHTTPHandler(port int, pattern string, handler http.Handler) {
	s.httpServersMu.Lock()
	defer s.httpServersMu.Unlock()

	if s.httpServers == nil {
		s.httpServers = make(map[int]*http.ServeMux)
	}

	mux, ok := s.httpServers[port]
	if !ok {
		mux = http.NewServeMux()
		s.httpServers[port] = mux
	}

	mux.Handle(pattern, handler)
}

func (s *Service) startHTTPServers(ctx context.Context, fail context.CancelCauseFunc) error {
	s.httpServersMu.Lock()
	defer s.httpServersMu.Unlock()
	// Bind the entire set before launching goroutines. If any address is
	// unavailable, release the acquired ports and leave the router stopped.
	ports := slices.Sorted(maps.Keys(s.httpServers))
	listeners := make([]net.Listener, 0, len(ports))
	for _, port := range ports {
		host := s.Conf.HTTPBindHost
		if s.Conf.MetricsEnabled && port == s.Conf.MetricsPort && s.Conf.MetricsBindHost != "" {
			host = s.Conf.MetricsBindHost
		}
		addr := net.JoinHostPort(host, strconv.Itoa(port))
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
		if err != nil {
			for _, open := range listeners {
				_ = open.Close()
			}
			return fmt.Errorf("protoflow: listen on %s: %w", addr, err)
		}
		listeners = append(listeners, ln)
	}
	for i, ln := range listeners {
		server := &http.Server{
			Addr: ln.Addr().String(), Handler: s.httpServers[ports[i]],
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
		}
		s.Logger.Info("Starting HTTP server", loggingpkg.LogFields{"address": server.Addr})
		s.runningServers = append(s.runningServers, server)
		go func() {
			if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.Logger.Error("HTTP server stopped", err, loggingpkg.LogFields{"address": server.Addr})
				fail(fmt.Errorf("protoflow: serve %s: %w", server.Addr, err))
			}
		}()
	}
	return nil
}

func (s *Service) stopHTTPServers() {
	s.httpServersMu.Lock()
	defer s.httpServersMu.Unlock()

	for _, srv := range s.runningServers {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
			s.Logger.Error("Failed to gracefully shut down HTTP server", err, loggingpkg.LogFields{"address": srv.Addr})
		}
		cancel()
	}
	s.runningServers = nil
}
