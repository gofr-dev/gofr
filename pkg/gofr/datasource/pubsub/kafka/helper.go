package kafka

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/segmentio/kafka-go"

	"gofr.dev/pkg/gofr/datasource/pubsub"
)

// normalizeStartOffset replaces a start offset that a consumer group cannot use with the
// latest offset. kafka-go accepts only FirstOffset, LastOffset or 0 (earliest) there and
// panics in NewReader for anything else.
func normalizeStartOffset(conf *Config, logger pubsub.Logger) {
	switch conf.OffSet {
	case int(kafka.FirstOffset), int(kafka.LastOffset), 0:
		return
	}

	logger.Errorf("unsupported PUBSUB_OFFSET %d: a consumer group can start only from 0 or -2 (earliest) "+
		"or -1 (latest), using -1", conf.OffSet)

	conf.OffSet = int(kafka.LastOffset)
}

func validateConfigs(conf *Config) error {
	if err := validateRequiredFields(conf); err != nil {
		return err
	}

	setDefaultSecurityProtocol(conf)

	if err := validateSASLConfigs(conf); err != nil {
		return err
	}

	if err := validateTLSConfigs(conf); err != nil {
		return err
	}

	if err := validateSecurityProtocol(conf); err != nil {
		return err
	}

	return nil
}

func validateRequiredFields(conf *Config) error {
	if len(conf.Brokers) == 0 {
		return errBrokerNotProvided
	}

	if conf.BatchSize <= 0 {
		return fmt.Errorf("batch size must be greater than 0: %w", errBatchSize)
	}

	if conf.BatchBytes <= 0 {
		return fmt.Errorf("batch bytes must be greater than 0: %w", errBatchBytes)
	}

	if conf.BatchTimeout <= 0 {
		return fmt.Errorf("batch timeout must be greater than 0: %w", errBatchTimeout)
	}

	return nil
}

// retryConnect handles the retry mechanism for connecting to the Kafka broker.
func (k *kafkaClient) retryConnect(ctx context.Context) {
	timer := time.NewTimer(defaultRetryTimeout)
	defer timer.Stop()

	for {
		select {
		case <-k.closed:
			return
		case <-ctx.Done():
			return
		case <-timer.C:
			timer.Reset(defaultRetryTimeout)
		}

		err := k.initialize(ctx)
		if err != nil {
			// Close landed while this dial was in flight. Nothing was
			// published and the dialed conn is already shut; logging a
			// connect failure here would be misleading.
			if errors.Is(err, errClientClosed) {
				return
			}

			var brokers any

			if len(k.config.Brokers) > 1 {
				brokers = k.config.Brokers
			} else {
				brokers = k.config.Brokers[0]
			}

			k.logger.Errorf("could not connect to Kafka at '%v', error: %v", brokers, err)

			continue
		}

		return
	}
}

func (k *kafkaClient) isConnected() bool {
	k.connMu.RLock()
	defer k.connMu.RUnlock()

	return k.isConnectedLocked()
}

// isConnectedLocked probes the admin connection. The caller must already hold
// connMu (read or write); used by ensureConnected to avoid re-acquiring the
// lock between the unlocked fast path and the locked double-check.
func (k *kafkaClient) isConnectedLocked() bool {
	if k.conn == nil {
		return false
	}

	_, err := k.conn.Controller()

	return err == nil
}

// ensureConnected verifies the admin connection is alive and, if not, makes a
// single attempt to re-dial the brokers. Kafka brokers silently drop idle TCP
// connections after their configured idle timeout (default
// connections.max.idle.ms = 10 min), so without a runtime reconnect path the
// admin conn pool dialed once in initialize() stays stale forever and every
// Subscribe/Query call returns errClientNotConnected even though the cluster
// is healthy.
//
// The reconnect is serialized on connMu — a dedicated lock that does not
// block subscribers holding the reader-map lock (k.mu). Only k.conn and
// k.dialer are refreshed; in-flight writers and per-topic readers manage
// their own connections via segmentio/kafka-go.
func (k *kafkaClient) ensureConnected(ctx context.Context) bool {
	if k.isConnected() {
		return true
	}

	k.connMu.Lock()
	defer k.connMu.Unlock()

	// Re-check inside the write lock — another goroutine may have
	// already reconnected while we were waiting on the mutex.
	if k.isConnectedLocked() {
		return true
	}

	if err := k.reconnectAdminLocked(ctx); err != nil {
		// Throttle error-level logs: in a high-QPS service every
		// failed Subscribe/Query would otherwise log Errorf, swamping
		// the log pipeline while the cluster is unreachable. Log at
		// error once per reconnectErrLogInterval; in between, log at
		// debug so the failure is still observable when needed.
		now := time.Now()
		if now.After(k.reconnectErrLogAt) {
			k.logger.Errorf("kafka admin reconnect failed: %v", err)
			k.reconnectErrLogAt = now.Add(reconnectErrLogInterval)
		} else {
			k.logger.Debugf("kafka admin reconnect failed: %v", err)
		}

		return false
	}

	// Reset the throttle so the next outage starts with an Errorf again.
	k.reconnectErrLogAt = time.Time{}
	k.logger.Log("reconnected to kafka after stale admin connection")

	return true
}

// reconnectAdminLocked re-dials the broker-facing admin connections used for
// Controller/CreateTopic/DeleteTopic and the isConnected health probe. The
// caller MUST hold connMu for writing. It deliberately does not touch the
// writer or reader map — those keep their own connections.
func (k *kafkaClient) reconnectAdminLocked(ctx context.Context) error {
	conn, err := k.connect(ctx, k.dialer)
	if err != nil {
		return err
	}

	old := k.conn
	k.conn = conn
	k.dialer = conn.dialer

	// Safe to close while holding the write lock: no other goroutine can
	// be using the old multiConn because admin entry points all take
	// connMu.RLock before touching k.conn.
	if old != nil {
		_ = old.Close()
	}

	return nil
}

// connect reuses known, the dialer that connected before, or chooses one if
// there is none. A client that reached the broker securely therefore never
// falls back to plaintext later.
func (k *kafkaClient) connect(ctx context.Context, known *kafka.Dialer) (*multiConn, error) {
	if known != nil {
		return k.dialWith(ctx, known, k.logger)
	}

	return k.dial(ctx)
}

// dial connects to the brokers with the configured security protocol.
//
// A protocol that is not uppercase used to be ignored, and the client connected
// in plaintext, so an app with such a value and a plaintext listener works. To
// keep it working, a failed secure connect is retried in plaintext for those
// values only. An uppercase value never falls back.
//
// The brokers that fail in the secure attempt are logged at ERROR only if the
// fallback does not connect either: an app that works must not raise alerts.
func (k *kafkaClient) dial(ctx context.Context) (*multiConn, error) {
	if !allowsPlaintextFallback(k.config.SecurityProtocol) {
		return k.dialConfigured(ctx, k.logger)
	}

	held := &heldErrors{Logger: k.logger}

	conn, err := k.dialConfigured(ctx, held)
	if err == nil {
		held.writeTo(k.logger.Errorf)

		return conn, nil
	}

	plain, plainErr := k.dialPlaintext(ctx)
	if plainErr != nil {
		held.writeTo(k.logger.Errorf)
		k.logger.Debugf("kafka plaintext fallback not used: %v", plainErr)

		return nil, err
	}

	held.writeTo(k.logger.Debugf)

	k.plaintextWarnOnce.Do(func() {
		logWarnf(k.logger, "KAFKA_SECURITY_PROTOCOL '%s' could not connect with %s (%v); falling back to plaintext as before; "+
			"set PLAINTEXT or fix the broker; this fallback will be removed in a future release",
			k.config.SecurityProtocol, strings.ToUpper(k.config.SecurityProtocol), err)
	})

	return plain, nil
}

// heldErrors keeps ERROR lines until it is known at which level they belong.
type heldErrors struct {
	pubsub.Logger
	lines []string
}

func (h *heldErrors) Errorf(format string, args ...any) {
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
}

func (h *heldErrors) writeTo(logf func(format string, args ...any)) {
	for _, line := range h.lines {
		logf("%s", line)
	}
}

// errorsAsDebug logs ERROR lines at DEBUG.
type errorsAsDebug struct{ pubsub.Logger }

func (e errorsAsDebug) Errorf(format string, args ...any) { e.Debugf(format, args...) }

func (k *kafkaClient) dialConfigured(ctx context.Context, logger pubsub.Logger) (*multiConn, error) {
	dialer, err := setupDialer(&k.config)
	if err != nil {
		return nil, err
	}

	return k.dialWith(ctx, dialer, logger)
}

// dialPlaintext connects without TLS and SASL, and returns the connection only
// if a broker answers on it. A plaintext dial just opens a TCP connection, so it
// also succeeds against a TLS or SASL listener that then rejects every request.
// Its failures are logged at DEBUG: the secure attempt already reports the broker.
func (k *kafkaClient) dialPlaintext(ctx context.Context) (*multiConn, error) {
	conn, err := k.dialWith(ctx, newPlaintextDialer(), errorsAsDebug{k.logger})
	if err != nil {
		return nil, err
	}

	// A listener that never answers must not block the caller.
	conn.setDeadline(time.Now().Add(defaultRetryTimeout))

	if _, err := conn.Controller(); err != nil {
		return nil, errors.Join(err, conn.Close())
	}

	conn.setDeadline(time.Time{})

	return conn, nil
}

func (k *kafkaClient) dialWith(ctx context.Context, dialer *kafka.Dialer, logger pubsub.Logger) (*multiConn, error) {
	dialing := dialer

	// Before SASL was applied to these values the client did not wait for the
	// broker to answer, so a silent broker must not block it forever now.
	if dialer.SASLMechanism != nil && allowsPlaintextFallback(k.config.SecurityProtocol) {
		bounded, stop := boundSASL(dialer)
		defer stop()

		dialing = bounded
	}

	conns, err := connectToBrokers(ctx, k.config.Brokers, dialing, logger)
	if err != nil {
		return nil, err
	}

	return &multiConn{conns: conns, dialer: dialer}, nil
}

// boundSASL returns a copy of dialer that closes a connection whose SASL
// exchange takes longer than the dial timeout. kafka-go applies that timeout to
// TCP and TLS only, and waits for the SASL answers without a limit. The caller
// must call stop once dialing is done. The copy is for one dial at a time.
func boundSASL(dialer *kafka.Dialer) (bounded *kafka.Dialer, stop func()) {
	var watchdog *time.Timer

	stop = func() {
		if watchdog != nil {
			watchdog.Stop()
		}
	}

	clone := *dialer
	clone.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		// Brokers are dialed one after the other, so the previous one is done.
		stop()

		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}

		watchdog = time.AfterFunc(dialer.Timeout, func() { _ = conn.Close() })

		return conn, nil
	}

	return &clone, stop
}

// allowsPlaintextFallback reports whether protocol asks for SASL or TLS in a casing that used to be ignored.
func allowsPlaintextFallback(protocol string) bool {
	upper := strings.ToUpper(protocol)

	return protocol != upper && upper != protocolPlainText
}

// logWarnf logs at WARN when the logger supports it, as the pubsub Logger interface has no Warnf.
func logWarnf(logger pubsub.Logger, format string, args ...any) {
	if w, ok := logger.(interface{ Warnf(string, ...any) }); ok {
		w.Warnf(format, args...)

		return
	}

	logger.Errorf(format, args...)
}

func newPlaintextDialer() *kafka.Dialer {
	return &kafka.Dialer{
		Timeout:   defaultRetryTimeout,
		DualStack: true,
	}
}

func setupDialer(conf *Config) (*kafka.Dialer, error) {
	dialer := newPlaintextDialer()

	// The validators match the protocol case-insensitively, so the dialer must too.
	protocol := strings.ToUpper(conf.SecurityProtocol)

	if protocol == protocolSASL || protocol == protocolSASLSSL {
		mechanism, err := getSASLMechanism(conf.SASLMechanism, conf.SASLUser, conf.SASLPassword)
		if err != nil {
			return nil, err
		}

		dialer.SASLMechanism = mechanism
	}

	if protocol == protocolSSL || protocol == protocolSASLSSL {
		tlsConfig, err := createTLSConfig(&conf.TLS)
		if err != nil {
			return nil, err
		}

		dialer.TLS = tlsConfig
	}

	return dialer, nil
}

// connectToBrokers connects to Kafka brokers with context support.
//
// Exposed as a var so tests can stub the network dial in reconnectAdminLocked
// and initialize without spinning up a real broker. Production callers must
// not reassign this.
//
//nolint:gochecknoglobals // Test seam — see doc above. Reassigned only from tests via t.Cleanup.
var connectToBrokers = func(ctx context.Context, brokers []string, dialer *kafka.Dialer, logger pubsub.Logger) ([]Connection, error) {
	conns := make([]Connection, 0)

	if len(brokers) == 0 {
		return nil, errBrokerNotProvided
	}

	for _, broker := range brokers {
		conn, err := dialer.DialContext(ctx, "tcp", broker)
		if err != nil {
			logger.Errorf("failed to connect to broker %s: %v", broker, err)
			continue
		}

		conns = append(conns, conn)
	}

	if len(conns) == 0 {
		return nil, errFailedToConnectBrokers
	}

	return conns, nil
}

func createKafkaWriter(conf *Config, dialer *kafka.Dialer, logger pubsub.Logger) Writer {
	return kafka.NewWriter(kafka.WriterConfig{
		Brokers:      conf.Brokers,
		Dialer:       dialer,
		BatchSize:    conf.BatchSize,
		BatchBytes:   conf.BatchBytes,
		BatchTimeout: time.Duration(conf.BatchTimeout),
		Logger:       kafka.LoggerFunc(logger.Debugf),
	})
}

func (*kafkaClient) parseQueryArgs(args ...any) (offSet int64, limit int) {
	var offset int64

	limit = 10

	if len(args) > 0 {
		if val, ok := args[0].(int64); ok {
			offset = val
		}
	}

	if len(args) > 1 {
		if val, ok := args[1].(int); ok {
			limit = val
		}
	}

	return offset, limit
}

func (k *kafkaClient) createReader(topic string, offset int64) (*kafka.Reader, error) {
	// Snapshot the dialer: a reconnect swaps it under connMu. It carries the SASL and
	// TLS settings, without which the reader falls back to kafka.DefaultDialer.
	k.connMu.RLock()
	dialer := k.dialer
	k.connMu.RUnlock()

	reader := kafka.NewReader(kafka.ReaderConfig{
		Brokers:     k.config.Brokers,
		Topic:       topic,
		Partition:   k.config.Partition,
		MinBytes:    1,
		MaxBytes:    defaultMaxBytes,
		Dialer:      dialer,
		StartOffset: kafka.FirstOffset,
	})

	if err := reader.SetOffset(offset); err != nil {
		reader.Close()
		return nil, fmt.Errorf("failed to set offset: %w", err)
	}

	return reader, nil
}

// getReadContext bounds a read by defaultReadTimeout when the caller set no
// deadline. The caller must call the returned cancel once the read is done:
// without it the timer and the child context live on for the full timeout.
func (*kafkaClient) getReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		return context.WithTimeout(ctx, defaultReadTimeout)
	}

	return ctx, func() {}
}

func (k *kafkaClient) readMessages(ctx context.Context, reader *kafka.Reader, limit int) ([]byte, error) {
	var result []byte

	for i := 0; i < limit; i++ {
		msg, err := reader.ReadMessage(ctx)
		if err != nil {
			if k.isExpectedError(err) {
				break
			}

			return nil, fmt.Errorf("failed to read message: %w", err)
		}

		if len(result) > 0 {
			result = append(result, '\n')
		}

		result = append(result, msg.Value...)
	}

	return result, nil
}

func (*kafkaClient) isExpectedError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF)
}
