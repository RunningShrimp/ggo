// Package spi defines pure stdlib port interfaces for infrastructure adapters.
package spi

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ConfigFormat identifies the encoding of a configuration payload.
type ConfigFormat uint8

const (
	FormatUnknown ConfigFormat = iota
	FormatJSON
	FormatYAML
)

// ConfigEvent carries a full snapshot emitted by a ConfigSource.
type ConfigEvent struct {
	Data    []byte
	Format  ConfigFormat
	Version string
}

// ConfigSource abstracts static and dynamic configuration sources.
// Static sources return (nil, nil) from Watch.
type ConfigSource interface {
	Name() string
	Load(ctx context.Context) (ConfigEvent, error)
	Watch(ctx context.Context) (<-chan ConfigEvent, error)
}

// ServiceInstance represents a registered service endpoint across registries.
type ServiceInstance struct {
	ID, Name                           string
	Namespace, Group, Cluster, Version string
	Endpoints                          []string // e.g. "http://10.0.0.1:8080", "grpc://10.0.0.1:9090"
	Weight                             float64
	Ephemeral                          bool
	Metadata                           map[string]string
}

// Registry registers and deregisters the current service instance.
type Registry interface {
	Register(ctx context.Context, inst ServiceInstance) error
	Deregister(ctx context.Context, inst ServiceInstance) error
}

// Watcher delivers updated instance snapshots until Stop is called.
type Watcher interface {
	Next() ([]ServiceInstance, error)
	Stop() error
}

// Discovery resolves and watches downstream service instances.
type Discovery interface {
	Instances(ctx context.Context, service string) ([]ServiceInstance, error)
	Watch(ctx context.Context, service string) (Watcher, error)
}

// IsolationLevel specifies the transaction isolation level independently of database/sql.
// Values match standard SQL ordering for direct adapter conversion.
type IsolationLevel int

const (
	IsolationDefault IsolationLevel = iota
	IsolationReadUncommitted
	IsolationReadCommitted
	IsolationWriteCommitted
	IsolationRepeatableRead
	IsolationSnapshot
	IsolationSerializable
	IsolationLinearizable
)

// String returns the human-readable name of the isolation level.
func (i IsolationLevel) String() string {
	switch i {
	case IsolationDefault:
		return "Default"
	case IsolationReadUncommitted:
		return "Read Uncommitted"
	case IsolationReadCommitted:
		return "Read Committed"
	case IsolationWriteCommitted:
		return "Write Committed"
	case IsolationRepeatableRead:
		return "Repeatable Read"
	case IsolationSnapshot:
		return "Snapshot"
	case IsolationSerializable:
		return "Serializable"
	case IsolationLinearizable:
		return "Linearizable"
	default:
		return "IsolationLevel(" + strconv.Itoa(int(i)) + ")"
	}
}

// TxOption configures transaction behavior passed to TxManager.WithinTx.
type TxOption func(*TxOptions) error

// TxOptions captures resolved transaction options.
type TxOptions struct {
	Isolation IsolationLevel
	ReadOnly  bool
	Savepoint bool
}

func txOpt(fn func(*TxOptions) error) TxOption {
	return func(o *TxOptions) error {
		if o == nil {
			return errors.New("spi: nil TxOptions")
		}
		return fn(o)
	}
}

// WithIsolation sets the transaction isolation level.
func WithIsolation(level IsolationLevel) TxOption {
	return txOpt(func(o *TxOptions) error {
		if level < IsolationDefault || level > IsolationLinearizable {
			return errors.New("spi: invalid isolation level")
		}
		o.Isolation = level
		return nil
	})
}
func WithReadOnly(ro bool) TxOption {
	return txOpt(func(o *TxOptions) error { o.ReadOnly = ro; return nil })
}
func WithSavepoint(sp bool) TxOption {
	return txOpt(func(o *TxOptions) error { o.Savepoint = sp; return nil })
}

// TxManager executes fn inside a transaction boundary.
type TxManager interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error
}

// Limiter decides whether a request identified by key may proceed.
type Limiter interface {
	Allow(ctx context.Context, key string) (allowed bool, retryAfter time.Duration, err error)
}

// Message is the broker-agnostic envelope with raw payload and tracing headers.
type Message struct {
	ID, Source, Type, Subject string
	Time                      time.Time
	ContentType, TraceParent  string
	Topic                     string
	Key                       string
	IdempotencyKey            string
	Headers                   map[string]string
	Payload                   []byte
}

// Publisher sends messages to a topic or queue.
type Publisher interface {
	Publish(ctx context.Context, msg Message) error
}

// Subscriber consumes messages from a topic until ctx is canceled.
type Subscriber interface {
	Subscribe(ctx context.Context, topic string, fn func(ctx context.Context, msg Message) error) error
}

// TraceExtractor extracts trace and span identifiers from ctx without coupling to OTel.
type TraceExtractor func(ctx context.Context) (traceID, spanID string)

// Delivery settles once. Ack and Nack must respect cancellation and be idempotent.
type Delivery interface {
	Message() Message
	Ack(ctx context.Context) error
	Nack(ctx context.Context, requeue bool) error
}

// SubscribeOptions holds resolved consumer subscription settings.
type SubscribeOptions struct {
	ConsumerGroup         string
	Concurrency, Prefetch int // default 1 and 16, respectively
}

// SubscribeOption configures a DeliverySubscriber subscription.
type SubscribeOption func(*SubscribeOptions) error

func subscribeOpt(valid bool, msg string, set func(*SubscribeOptions)) SubscribeOption {
	return func(o *SubscribeOptions) error {
		if o == nil {
			return errors.New("spi: nil SubscribeOptions")
		}
		if !valid {
			return errors.New(msg)
		}
		set(o)
		return nil
	}
}

// WithConsumerGroup sets the trimmed consumer group name.
func WithConsumerGroup(group string) SubscribeOption {
	g := strings.TrimSpace(group)
	return subscribeOpt(g != "", "spi: consumer group must be non-empty", func(o *SubscribeOptions) { o.ConsumerGroup = g })
}

// WithConcurrency sets the number of concurrent delivery handlers.
func WithConcurrency(n int) SubscribeOption {
	return subscribeOpt(n > 0, "spi: concurrency must be positive", func(o *SubscribeOptions) { o.Concurrency = n })
}

// WithPrefetch sets the broker prefetch buffer size.
func WithPrefetch(n int) SubscribeOption {
	return subscribeOpt(n > 0, "spi: prefetch must be positive", func(o *SubscribeOptions) { o.Prefetch = n })
}

type DeliverySubscriber interface {
	SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, Delivery) error, opts ...SubscribeOption) error
}

var (
	ErrIdempotencyConflict   = errors.New("spi: idempotency key payload mismatch")
	ErrIdempotencyInFlight   = errors.New("spi: idempotency key already in flight")
	ErrIdempotencyStaleToken = errors.New("spi: idempotency claim token lost or expired")
)

type IdempotencyRecord struct {
	Key, RequestHash      string
	StatusCode            int
	Headers               map[string]string
	Body                  []byte
	InFlight              bool
	LeaseUntil, ExpiresAt time.Time
}

// IdempotencyStore atomically claims a scoped key, replays a completed result,
// or reports a hash conflict or active lease. Begin returns a fencing claimToken
// that the claimant must pass to Complete and Release; implementations return
// ErrIdempotencyStaleToken if ownership was lost or the lease expired.
type IdempotencyStore interface {
	Begin(ctx context.Context, scope, key, requestHash string, leaseTTL time.Duration) (rec *IdempotencyRecord, claimToken string, claimed bool, err error)
	Complete(ctx context.Context, scope, key, claimToken string, rec IdempotencyRecord, ttl time.Duration) error
	Release(ctx context.Context, scope, key, claimToken string) error
}

type EvalContext struct {
	TargetingKey, Tenant, Subject string
	Attributes                    map[string]any
}

// FlagEvaluator returns the caller's default when evaluation fails.
type FlagEvaluator interface {
	BoolValue(context.Context, string, bool, EvalContext) bool
	StringValue(context.Context, string, string, EvalContext) string
	IntValue(context.Context, string, int64, EvalContext) int64
}
