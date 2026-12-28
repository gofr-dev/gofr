//go:build !gofr_nopubsub

// The concrete pub/sub backends.
//
// They live behind a build tag because they are the heaviest thing a GoFr binary
// links: Google Pub/Sub alone brings grpc, the Google auth stack and s2a-go --
// 212 packages and 8.9 MB of binary between the three of them -- and a service
// that publishes to none of them still pays for all of them.
//
// The default build includes this file, so nothing changes unless a user asks
// for it with -tags gofr_nopubsub. Container.PubSub is typed as the pubsub.Client
// INTERFACE, which is what makes the swap possible without touching any public
// type or signature.

package container

import (
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/datasource/pubsub/google"
	"gofr.dev/pkg/gofr/datasource/pubsub/kafka"
	"gofr.dev/pkg/gofr/datasource/pubsub/mqtt"
)

// configTrue is the value a boolean config carries when set. It lives in this
// file rather than beside the other container constants because only this file
// uses it -- an untagged home would leave it unused, and so a lint failure, in a
// build made with -tags gofr_nopubsub.
const configTrue = "true"

// pubsubBackendsLinked reports whether the concrete pub/sub clients are compiled
// into this binary. Tests that assert on a real client consult it and skip when
// they are not, so the suite stays meaningful in both build configurations
// instead of failing in one.
const pubsubBackendsLinked = true

func (c *Container) createMqttPubSub(conf config.Config) pubsub.Client {
	return mqtt.New(c.mqttConfigFromEnv(conf), c.Logger, c.metricsManager)
}

// mqttConfigFromEnv builds the MQTT config from the MQTT_* environment variables.
func (c *Container) mqttConfigFromEnv(conf config.Config) *mqtt.Config {
	var qos byte

	port, err := strconv.Atoi(conf.GetOrDefault("MQTT_PORT", "0"))
	if err != nil {
		c.Logger.Error("Invalid value for MQTT_PORT, using default: 0")
	}

	order, _ := strconv.ParseBool(conf.GetOrDefault("MQTT_MESSAGE_ORDER", "false"))

	publishRetained, _ := strconv.ParseBool(conf.GetOrDefault("MQTT_PUBLISH_RETAINED", "false"))

	retrieveRetained, _ := strconv.ParseBool(conf.GetOrDefault("MQTT_RETRIEVE_RETAINED", "false"))

	keepAlive, err := time.ParseDuration(conf.Get("MQTT_KEEP_ALIVE"))
	if err != nil {
		keepAlive = 30 * time.Second

		c.Logger.Debug("MQTT_KEEP_ALIVE is not set or invalid, setting it to 30 seconds")
	}

	switch conf.Get("MQTT_QOS") {
	case "1":
		qos = 1
	case "2":
		qos = 2
	default:
		qos = 0
	}

	// MQTT_CLEAN_SESSION defaults to true; only an explicit false opts into a persistent session
	cleanSession, err := strconv.ParseBool(conf.GetOrDefault("MQTT_CLEAN_SESSION", configTrue))
	if err != nil {
		cleanSession = true

		c.Logger.Error("Invalid value for MQTT_CLEAN_SESSION, using default: true")
	}

	// MQTT_CLIENT_ID is read only for a persistent session, so replicas sharing an env do not
	// kick each other off the broker in the default mode
	var fixedClientID string
	if !cleanSession {
		fixedClientID = conf.Get("MQTT_CLIENT_ID")
	}

	return &mqtt.Config{
		Protocol:          conf.GetOrDefault("MQTT_PROTOCOL", "tcp"), // using tcp as default method to connect to broker
		Hostname:          conf.Get("MQTT_HOST"),
		Port:              port,
		Username:          conf.Get("MQTT_USER"),
		Password:          conf.Get("MQTT_PASSWORD"),
		ClientID:          conf.Get("MQTT_CLIENT_ID_SUFFIX"),
		QoS:               qos,
		Order:             order,
		RetrieveRetained:  retrieveRetained, //nolint:staticcheck,nolintlint // kept for backward compatibility
		PublishRetained:   publishRetained,
		KeepAlive:         keepAlive,
		CloseTimeout:      0 * time.Millisecond,
		PersistentSession: !cleanSession,
		FixedClientID:     fixedClientID,
	}
}

func (c *Container) createKafkaPubSub(conf config.Config) {
	if conf.Get("PUBSUB_BROKER") == "" {
		return
	}

	// Assigned only when a real client came back. kafka.New returns a bare nil *kafkaClient when it
	// rejects the config, and assigning that straight into the pubsub.Client interface is what
	// creates the typed nil in the first place: a non-nil interface holding a nil pointer, which
	// every `c.PubSub != nil` check in the codebase admits. The getters filter it as defense in
	// depth, but they cannot help a direct reader of the exported field.
	if client := kafka.New(c.kafkaConfigFromEnv(conf), c.Logger, c.metricsManager); client != nil {
		c.PubSub = client
	}
}

// kafkaConfigFromEnv builds the Kafka config from the PUBSUB_* and KAFKA_* environment variables.
func (c *Container) kafkaConfigFromEnv(conf config.Config) *kafka.Config {
	partition, err := strconv.Atoi(conf.GetOrDefault("PARTITION_SIZE", "0"))
	if err != nil {
		c.Logger.Error("Invalid value for PARTITION_SIZE, using default: 0")
	}

	// PUBSUB_OFFSET determines the starting position for message consumption in Kafka.
	// This allows control over whether to read historical messages or only new ones:
	// - Default value -1: Start from the latest offset (only consume new messages after consumer starts)
	// - Value 0 or -2: Start from the earliest offset (read all historical messages from the beginning)
	// Any other value is logged as an error and replaced by -1 when the Kafka client builds its first
	// reader, because a consumer group cannot start from a specific offset position. An app that only
	// publishes builds no reader, so nothing is logged for it.
	// This is particularly important for scenarios like message replay, recovery from failures,
	// or when you only want to process messages that arrive after the consumer is initialized.
	offSet := c.kafkaInt(conf, "PUBSUB_OFFSET", -1)
	batchSize := c.kafkaInt(conf, "KAFKA_BATCH_SIZE", kafka.DefaultBatchSize)
	batchBytes := c.kafkaInt(conf, "KAFKA_BATCH_BYTES", kafka.DefaultBatchBytes)
	batchTimeout := c.kafkaInt(conf, "KAFKA_BATCH_TIMEOUT", kafka.DefaultBatchTimeout)

	tlsConf := kafka.TLSConfig{
		CertFile:           conf.Get("KAFKA_TLS_CERT_FILE"),
		KeyFile:            conf.Get("KAFKA_TLS_KEY_FILE"),
		CACertFile:         conf.Get("KAFKA_TLS_CA_CERT_FILE"),
		InsecureSkipVerify: conf.Get("KAFKA_TLS_INSECURE_SKIP_VERIFY") == configTrue,
	}

	return &kafka.Config{
		Brokers:          strings.Split(conf.Get("PUBSUB_BROKER"), ","),
		Partition:        partition,
		ConsumerGroupID:  conf.Get("CONSUMER_ID"),
		OffSet:           offSet,
		BatchSize:        batchSize,
		BatchBytes:       batchBytes,
		BatchTimeout:     batchTimeout,
		SecurityProtocol: conf.Get("KAFKA_SECURITY_PROTOCOL"),
		SASLMechanism:    conf.Get("KAFKA_SASL_MECHANISM"),
		SASLUser:         conf.Get("KAFKA_SASL_USERNAME"),
		SASLPassword:     conf.Get("KAFKA_SASL_PASSWORD"),
		TLS:              tlsConf,
	}
}

// kafkaInt returns the int configured for key, or defaultVal if unset or invalid. Atoi returns 0 on
// failure, which Kafka rejects for the batch settings and which means "earliest" for the offset, so
// the default has to be assigned, not just logged.
func (c *Container) kafkaInt(conf config.Config, key string, defaultVal int) int {
	val, err := strconv.Atoi(conf.GetOrDefault(key, strconv.Itoa(defaultVal)))
	if err != nil {
		c.Logger.Errorf("Invalid value for %s, using default: %d", key, defaultVal)

		return defaultVal
	}

	return val
}

func (c *Container) createGooglePubSub(conf config.Config) {
	// See createKafkaPubSub: google.New returns a typed nil for an incomplete config, and only a
	// real client may reach the exported field.
	if client := google.New(c.googleConfigFromEnv(conf), c.Logger, c.metricsManager); client != nil {
		c.PubSub = client
	}
}

// googleConfigFromEnv builds the Google Pub/Sub config from the GOOGLE_* environment variables.
func (c *Container) googleConfigFromEnv(conf config.Config) google.Config {
	return google.Config{
		ProjectID:              conf.Get("GOOGLE_PROJECT_ID"),
		SubscriptionName:       conf.Get("GOOGLE_SUBSCRIPTION_NAME"),
		MaxOutstandingMessages: c.googlePubSubInt(conf, "GOOGLE_MAX_OUTSTANDING_MESSAGES", google.DefaultMaxOutstandingMessages),
		MaxOutstandingBytes:    c.googlePubSubInt(conf, "GOOGLE_MAX_OUTSTANDING_BYTES", google.DefaultMaxOutstandingBytes),
		NumGoroutines:          c.googlePubSubInt(conf, "GOOGLE_NUM_GOROUTINES", google.DefaultNumGoroutines),
	}
}

// googlePubSubInt returns the int configured for key, or defaultVal if unset or invalid.
func (c *Container) googlePubSubInt(conf config.Config, key string, defaultVal int) int {
	raw := conf.GetOrDefault(key, strconv.Itoa(defaultVal))

	val, err := strconv.Atoi(raw)
	if err != nil {
		c.Logger.Errorf("invalid value %q for %s, using default: %d", raw, key, defaultVal)

		return defaultVal
	}

	return val
}
