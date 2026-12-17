package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/drblury/protoflow/internal/awssettings"
	"github.com/drblury/protoflow/transport"
	"github.com/drblury/protoflow/transport/postgres"
)

// Config groups the Pub/Sub settings required to initialise the Service. Each
// transport only uses the keys that are relevant to it.
type Config struct {
	// PubSubSystem selects a registered transport. The zero value uses channel.
	PubSubSystem string

	// Kafka configuration.
	KafkaBrokers       []string
	KafkaClientID      string
	KafkaConsumerGroup string
	// KafkaInitialOffset sets the first offset for a new group (oldest or newest).
	// The empty string retains the Kafka client's default.
	KafkaInitialOffset string

	// RabbitMQ configuration.
	RabbitMQURL string

	// NATS configuration.
	NATSURL string
	// NATSConsumerGroup shares work within a Core queue group or JetStream
	// durable. Leave empty for Core broadcasts and legacy JetStream names.
	NATSConsumerGroup string
	// JetStream settings for new streams and durable subscriptions.
	NATSStreamName string
	NATSMaxDeliver int
	NATSAckWait    time.Duration

	// HTTP configuration.
	HTTPServerAddress string
	// HTTPPublisherURL is the base URL where messages will be sent.
	HTTPPublisherURL string
	// HTTPMaxMessageBytes caps incoming HTTP messages. Zero uses the 8 MiB default.
	HTTPMaxMessageBytes int64

	// I/O configuration.
	// IOFile is the path to the file used for persistence.
	IOFile string

	// SQLite configuration.
	// SQLiteFile is the path to the SQLite database file.
	// Use ":memory:" for an in-memory database (useful for testing).
	SQLiteFile string

	// SQLMaxDeliver includes the first native SQLite or PostgreSQL delivery.
	// Zero retains the transport default. Set one for immediate dead-letter
	// handling on a negative acknowledgement. See transport.SQLDeliveryLimit.
	SQLMaxDeliver int

	// PostgreSQL configuration.
	// PostgresURL is the PostgreSQL connection string.
	// Example: "postgres://user:password@localhost:5432/dbname?sslmode=disable"
	PostgresURL string

	// PostgresMaxOpenConns limits the native queue pool per process. Zero
	// uses the default of 10. Transactional work reserves two connections.
	PostgresMaxOpenConns int

	// PostgresRequireSchema requires pre-applied queue migrations on startup.
	PostgresRequireSchema bool
	// PostgresMaxInterruptions holds an uncommitted delivery after this many
	// consecutive expired claims. Zero counts interruptions without holding.
	PostgresMaxInterruptions int

	// PostgresTimeouts applies to opt-in inbox transactions. By default
	// PostgreSQL limits each statement and each idle period to 15 seconds.
	PostgresTimeouts postgres.TransactionTimeouts

	// PoisonQueue receives messages that cannot be processed even after retries.
	PoisonQueue string

	// AWS (SNS/SQS) configuration.
	AWSRegion          string
	AWSAccountID       string
	AWSAccessKeyID     string
	AWSSecretAccessKey string
	// AWSEndpoint overrides SNS and SQS with the same HTTP(S) URL. For a
	// local emulator, also supply a pair of disposable test credentials.
	AWSEndpoint string

	// RetryMiddleware tuning. Zero values fall back to library defaults.
	RetryMaxRetries      int
	RetryInitialInterval time.Duration
	RetryMaxInterval     time.Duration

	// HTTPBindHost is the numeric address for registered HTTP handlers,
	// including the dashboard and metrics. Empty preserves the wildcard bind.
	HTTPBindHost string
	// MetricsBindHost overrides HTTPBindHost on a dedicated metrics port.
	MetricsBindHost string

	// Metrics configuration.
	MetricsEnabled bool
	// MetricsPort is the port where Prometheus metrics will be exposed.
	MetricsPort int

	// WebUI configuration.
	WebUIEnabled bool
	// OperationsToken enables protected event traces and scoped DLQ operations.
	// Use a dedicated random 32–256 byte visible ASCII bearer token.
	OperationsToken string `json:"-" yaml:"-"`
	// OperationsReadToken independently enables read-only operator access.
	OperationsReadToken string `json:"-" yaml:"-"`
	// WebUIPort is the port where the WebUI API will be exposed. Defaults to 8081.
	WebUIPort int
	// WebUICORSAllowedOrigins specifies allowed origins for CORS. Use "*" for development
	// or specific origins like "https://example.com" for production. Empty disables CORS headers.
	WebUICORSAllowedOrigins []string
}

// Getter methods to implement transport.Config interface.
func (c *Config) GetPubSubSystem() string {
	if c.PubSubSystem == "" {
		return "channel"
	}
	return c.PubSubSystem
}
func (c *Config) GetKafkaClientID() string       { return c.KafkaClientID }
func (c *Config) GetKafkaInitialOffset() string  { return c.KafkaInitialOffset }
func (c *Config) GetKafkaBrokers() []string      { return c.KafkaBrokers }
func (c *Config) GetKafkaConsumerGroup() string  { return c.KafkaConsumerGroup }
func (c *Config) GetRabbitMQURL() string         { return c.RabbitMQURL }
func (c *Config) GetNATSConsumerGroup() string   { return c.NATSConsumerGroup }
func (c *Config) GetNATSStreamName() string      { return c.NATSStreamName }
func (c *Config) GetNATSMaxDeliver() int         { return c.NATSMaxDeliver }
func (c *Config) GetNATSAckWait() time.Duration  { return c.NATSAckWait }
func (c *Config) GetNATSURL() string             { return c.NATSURL }
func (c *Config) GetHTTPMaxMessageBytes() int64  { return c.HTTPMaxMessageBytes }
func (c *Config) GetHTTPServerAddress() string   { return c.HTTPServerAddress }
func (c *Config) GetHTTPPublisherURL() string    { return c.HTTPPublisherURL }
func (c *Config) GetIOFile() string              { return c.IOFile }
func (c *Config) GetSQLMaxDeliver() int          { return c.SQLMaxDeliver }
func (c *Config) GetSQLiteFile() string          { return c.SQLiteFile }
func (c *Config) GetPostgresRequireSchema() bool { return c.PostgresRequireSchema }
func (c *Config) GetPostgresMaxOpenConns() int   { return c.PostgresMaxOpenConns }
func (c *Config) GetPostgresURL() string         { return c.PostgresURL }
func (c *Config) GetAWSRegion() string           { return c.AWSRegion }
func (c *Config) GetAWSAccountID() string        { return c.AWSAccountID }
func (c *Config) GetAWSAccessKeyID() string      { return c.AWSAccessKeyID }
func (c *Config) GetAWSSecretAccessKey() string  { return c.AWSSecretAccessKey }
func (c *Config) GetAWSEndpoint() string         { return c.AWSEndpoint }

func (c Config) String() string {
	// Create a copy to avoid modifying the original
	copy := c
	if copy.OperationsToken != "" {
		copy.OperationsToken = "***REDACTED***"
	}
	if copy.OperationsReadToken != "" {
		copy.OperationsReadToken = "***REDACTED***"
	}
	if copy.AWSSecretAccessKey != "" {
		copy.AWSSecretAccessKey = "***REDACTED***"
	}
	if copy.AWSAccessKeyID != "" {
		copy.AWSAccessKeyID = "***REDACTED***"
	}
	// Redact credentials that may be embedded in connection URLs
	if copy.RabbitMQURL != "" {
		copy.RabbitMQURL = redactURLCredentials(copy.RabbitMQURL)
	}
	if copy.NATSURL != "" {
		copy.NATSURL = redactURLCredentials(copy.NATSURL)
	}
	if copy.PostgresURL != "" {
		copy.PostgresURL = redactURLCredentials(copy.PostgresURL)
	}
	copy.AWSEndpoint = redactURLCredentials(copy.AWSEndpoint)
	copy.HTTPPublisherURL = redactURLCredentials(copy.HTTPPublisherURL)
	// Use a type alias to avoid infinite recursion when printing
	type configAlias Config
	return fmt.Sprintf("%+v", configAlias(copy))
}

// GoString applies the same redaction to %#v debug formatting.
func (c Config) GoString() string { return c.String() }

// LogValue also protects structured slog handlers, which otherwise serialize
// exported fields without consulting String.
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

// redactURLCredentials hides passwords, bearer-style NATS user info, query
// strings and fragments. Opaque DSNs are never safe to reformat.
func redactURLCredentials(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || strings.Contains(rawURL, ",") {
		// If parsing fails, redact the whole thing to be safe
		return "***REDACTED_URL***"
	}
	if parsed.User != nil {
		if _, hasPassword := parsed.User.Password(); hasPassword {
			parsed.User = url.UserPassword(parsed.User.Username(), "***REDACTED***")
		} else if parsed.Scheme == "nats" || parsed.Scheme == "tls" || parsed.Scheme == "ws" || parsed.Scheme == "wss" {
			parsed.User = url.User("REDACTED")
		}
	}
	if parsed.RawQuery != "" {
		parsed.RawQuery = "REDACTED"
	}
	if parsed.Fragment != "" {
		parsed.Fragment = "REDACTED"
	}
	return parsed.String()
}

// Validate checks that the configuration has all required fields for the selected transport.
// Returns an error describing any missing or invalid configuration.
// Note: validation of pubsub system values is lenient to allow custom transport factories.
func (c *Config) Validate() error {
	var errs []error

	errs = append(errs, c.validateTransport()...)
	if c.PostgresMaxInterruptions < 0 || c.PostgresMaxInterruptions > 1_000_000 {
		errs = append(errs, errors.New("postgres: PostgresMaxInterruptions must be 0 through 1000000"))
	}
	switch strings.ToLower(c.PubSubSystem) {
	case "sqlite", "postgres", "postgresql":
		if _, err := transport.SQLDeliveryLimit(c); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, c.validateRetry()...)
	errs = append(errs, c.validatePorts()...)
	errs = append(errs, c.validateOperations()...)

	return errors.Join(errs...)
}

// validateTransport checks transport-specific required fields.
func (c *Config) validateTransport() []error {
	switch strings.ToLower(c.PubSubSystem) {
	case "kafka":
		if c.KafkaInitialOffset != "" && c.KafkaInitialOffset != "oldest" && c.KafkaInitialOffset != "newest" {
			return []error{errors.New("kafka: initial offset must be oldest or newest")}
		}
		if len(c.KafkaBrokers) == 0 {
			return []error{errors.New("kafka: brokers are required")}
		}
	case "rabbitmq":
		if c.RabbitMQURL == "" {
			return []error{errors.New("rabbitmq: URL is required")}
		}
	case "nats", "nats-jetstream":
		return c.validateNATS()
	case "postgres", "postgresql":
		if c.PostgresURL == "" {
			return []error{errors.New("postgres: URL is required")}
		}
		if err := c.PostgresTimeouts.Validate(); err != nil {
			return []error{err}
		}
		if _, err := transport.PostgresPoolSize(c); err != nil {
			return []error{err}
		}
	case "aws":
		return c.validateAWS()
	}
	// http, io, channel, gochannel, "", and custom transports have no required config
	return nil
}

func (c *Config) validateAWS() []error {
	if c.AWSRegion == "" {
		return []error{errors.New("aws: region is required")}
	}
	if err := awssettings.StaticKeys(c.AWSAccessKeyID, c.AWSSecretAccessKey); err != nil {
		return []error{err}
	}
	if _, err := awssettings.Endpoint(c.AWSEndpoint); err != nil {
		return []error{err}
	}
	return nil
}

func (c *Config) validateNATS() []error {
	if c.NATSURL == "" {
		return []error{errors.New("nats: URL is required")}
	}
	if strings.ContainsAny(c.NATSConsumerGroup, " \t\r\n\x00") {
		return []error{errors.New("nats: invalid consumer group")}
	}
	if strings.EqualFold(c.PubSubSystem, "nats-jetstream") {
		if strings.ContainsAny(c.NATSStreamName, ". *>/\\\t\r\n\x00") {
			return []error{errors.New("nats: invalid JetStream stream name")}
		}
		if c.NATSMaxDeliver < 0 || c.NATSAckWait < 0 {
			return []error{errors.New("nats: max deliveries and ack wait cannot be negative")}
		}
	}
	return nil
}

// validateRetry checks retry configuration values.
func (c *Config) validateRetry() []error {
	var errs []error
	if c.RetryMaxRetries < 0 {
		errs = append(errs, errors.New("retry: max retries cannot be negative"))
	}
	if c.RetryInitialInterval < 0 {
		errs = append(errs, errors.New("retry: initial interval cannot be negative"))
	}
	if c.RetryMaxInterval < 0 {
		errs = append(errs, errors.New("retry: max interval cannot be negative"))
	}
	if c.RetryMaxInterval > 0 && c.RetryInitialInterval > 0 && c.RetryInitialInterval > c.RetryMaxInterval {
		errs = append(errs, errors.New("retry: initial interval cannot exceed max interval"))
	}
	return errs
}

// validatePorts checks port configuration values.
func (c *Config) validatePorts() []error {
	var errs []error
	for _, host := range []string{c.HTTPBindHost, c.MetricsBindHost} {
		if host != "" {
			if _, err := netip.ParseAddr(host); err != nil {
				errs = append(errs, errors.New("HTTP bind host must be an IPv4 or IPv6 address"))
			}
		}
	}
	webPort := c.WebUIPort
	if webPort == 0 {
		webPort = 8081
	}
	if c.WebUIEnabled && c.MetricsEnabled && webPort == c.MetricsPort && c.MetricsBindHost != "" && c.MetricsBindHost != c.HTTPBindHost {
		errs = append(errs, errors.New("dashboard and metrics sharing a port must use the same bind address"))
	}
	if c.HTTPMaxMessageBytes < 0 {
		errs = append(errs, errors.New("HTTP message limit must not be negative"))
	}
	if c.MetricsPort < 0 || c.MetricsPort > 65535 {
		errs = append(errs, fmt.Errorf("metrics: invalid port %d", c.MetricsPort))
	}
	if c.WebUIPort < 0 || c.WebUIPort > 65535 {
		errs = append(errs, fmt.Errorf("webui: invalid port %d", c.WebUIPort))
	}
	return errs
}

func (c *Config) validateOperations() []error {
	if c.OperationsToken == "" && c.OperationsReadToken == "" {
		return nil
	}
	if !c.WebUIEnabled {
		return []error{errors.New("operations requires WebUIEnabled")}
	}
	if c.OperationsToken == c.OperationsReadToken {
		return []error{errors.New("operations read and replay tokens must be distinct")}
	}
	for _, token := range []string{c.OperationsToken, c.OperationsReadToken} {
		if token != "" && !validOperationsToken(token) {
			return []error{errors.New("operations token must contain 32 to 256 visible ASCII characters")}
		}
	}
	return nil
}

func validOperationsToken(token string) bool {
	if len(token) < 32 || len(token) > 256 {
		return false
	}
	for i := range len(token) {
		if token[i] < '!' || token[i] > '~' {
			return false
		}
	}
	return true
}

// ValidateConfig is a convenience function to validate a config pointer.
// Returns nil if the config is valid.
func ValidateConfig(c *Config) error {
	if c == nil {
		return errors.New("config is nil")
	}
	return c.Validate()
}
