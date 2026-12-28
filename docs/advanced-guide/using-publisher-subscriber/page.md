---
description: "Build pub/sub services in GoFr with Kafka, NATS, Google Pub/Sub, MQTT, and more. Decouple producers and consumers for scalable async event-driven architectures."
nextjs:
  metadata:
    title: "Publisher-Subscriber in GoFr — Async Messaging Patterns"
    description: "Build pub/sub services in GoFr with Kafka, NATS, Google Pub/Sub, MQTT, and more. Decouple producers and consumers for scalable async event-driven architectures."
---

# Publisher Subscriber

Publisher Subscriber is an architectural design pattern for asynchronous communication between different entities.
These could be different applications or different instances of the same application.
Thus, the movement of messages between the components is made possible without the components being aware of each other's
identities, meaning the components are decoupled.
This makes the application/system more flexible and scalable as each component can be
scaled and maintained according to its own requirement.

## Design choice

In GoFr application if a user wants to use the Publisher-Subscriber design, it supports several message brokers,
including Apache Kafka, Google PubSub, MQTT, NATS JetStream, Redis Pub/Sub, Azure Event Hubs, and Amazon SQS.
The initialization of the PubSub is done in an IoC container which handles the PubSub client dependency.
With this, the control lies with the framework and thus promotes modularity, testability, and re-usability.
Users can do publish and subscribe to multiple topics in a single application, by providing the topic name.
Users can access the methods of the container to get the Publisher and Subscriber interface to perform subscription
to get a single message or publish a message on the message broker.
> Container is part of the GoFr Context

## Configuration and Setup

Some of the configurations that are required to configure the PubSub backend that an application is to use
that are specific for the type of message broker user wants to use.
`PUBSUB_BACKEND` defines which message broker the application needs to use.

### Kafka

#### Configs
{% table %}
- Name
- Description
- Required
- Default
- Example
- Valid format

---

- `PUBSUB_BACKEND`
- Using Apache Kafka as message broker.
- `+`
-
- `KAFKA`
- Not empty string

---

- `PUBSUB_BROKER`
- Address to connect to kafka broker. Multiple brokers can be added as comma separated values.
- `+`
-
- `localhost:9092` or `localhost:8087,localhost:8088,localhost:8089`
- Not empty string

---

- `CONSUMER_ID`
- Consumer group id to uniquely identify the consumer group.
- if consuming
-
- `order-consumer`
- Not empty string

---

- `PUBSUB_OFFSET`
- Determines from whence the consumer group should begin consuming when it finds a partition without a committed offset. Use `0` for the earliest message or `-1` for only new messages; any number other than `0`, `-1` or `-2` is logged as an error and `-1` is used.
- `-`
- `-1`
- `0`
- int

---

- `KAFKA_BATCH_SIZE`
- Limit on how many messages will be buffered before being sent to a partition.
- `-`
- `100`
- `10`
- Positive int

---

- `KAFKA_BATCH_BYTES`
- Limit the maximum size of a request in bytes before being sent to a partition.
- `-`
- `1048576`
- `65536`
- Positive int

---

- `KAFKA_BATCH_TIMEOUT`
- Time limit on how often incomplete message batches will be flushed to Kafka (in milliseconds).
- `-`
- `1000`
- `300`
- Positive int

---

- `KAFKA_SECURITY_PROTOCOL`
- Security protocol used to communicate with Kafka (e.g., PLAINTEXT, SSL, SASL_PLAINTEXT, SASL_SSL).
- `-`
- `PLAINTEXT`
- `SASL_SSL`
- String

---

- `KAFKA_SASL_MECHANISM`
- SASL mechanism for authentication (e.g., PLAIN, SCRAM-SHA-256, SCRAM-SHA-512).
- `-`
- `""`
- `PLAIN`
- String

---

- `KAFKA_SASL_USERNAME`
- Username for SASL authentication.
- `-`
- `""`
- `user`
- String

---

- `KAFKA_SASL_PASSWORD`
- Password for SASL authentication.
- `-`
- `""`
- `password`
- String

---

- `KAFKA_TLS_CERT_FILE`
- Path to the TLS certificate file.
- `-`
- `""`
- `/path/to/cert.pem`
- Path

---

- `KAFKA_TLS_KEY_FILE`
- Path to the TLS key file.
- `-`
- `""`
- `/path/to/key.pem`
- Path

---

- `KAFKA_TLS_CA_CERT_FILE`
- Path to the TLS CA certificate file.
- `-`
- `""`
- `/path/to/ca.pem`
- Path

---

- `KAFKA_TLS_INSECURE_SKIP_VERIFY`
- Skip TLS certificate verification.
- `-`
- `false`
- `true`
- Boolean

{% /table %}

```dotenv
PUBSUB_BACKEND=KAFKA# using apache kafka as message broker
PUBSUB_BROKER=localhost:9092
CONSUMER_ID=order-consumer
KAFKA_BATCH_SIZE=1000
KAFKA_BATCH_BYTES=1048576
KAFKA_BATCH_TIMEOUT=300
KAFKA_SASL_MECHANISM=PLAIN
KAFKA_SASL_USERNAME=user
KAFKA_SASL_PASSWORD=password
KAFKA_TLS_CERT_FILE=/path/to/cert.pem
KAFKA_TLS_KEY_FILE=/path/to/key.pem
KAFKA_TLS_CA_CERT_FILE=/path/to/ca.pem
KAFKA_TLS_INSECURE_SKIP_VERIFY=true
```

The SASL and TLS settings apply to every connection the Kafka client opens, including `Query`.

#### Docker setup
```shell
docker run --name kafka-1 -p 9092:9092 \
	-e KAFKA_ENABLE_KRAFT=yes \
	-e KAFKA_CFG_PROCESS_ROLES=broker,controller \
	-e KAFKA_CFG_CONTROLLER_LISTENER_NAMES=CONTROLLER \
	-e KAFKA_CFG_LISTENERS=PLAINTEXT://:9092,CONTROLLER://:9093 \
	-e KAFKA_CFG_LISTENER_SECURITY_PROTOCOL_MAP=CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT \
	-e KAFKA_CFG_ADVERTISED_LISTENERS=PLAINTEXT://127.0.0.1:9092 \
	-e KAFKA_CFG_AUTO_CREATE_TOPICS_ENABLE=true \
	-e KAFKA_BROKER_ID=1 \
	-e KAFKA_CFG_CONTROLLER_QUORUM_VOTERS=1@127.0.0.1:9093 \
	-e ALLOW_PLAINTEXT_LISTENER=yes \
	-e KAFKA_CFG_NODE_ID=1 \
	-v kafka_data:/bitnami \
	bitnami/kafka:3.4
```

### GOOGLE

#### Configs
```dotenv
PUBSUB_BACKEND=GOOGLE                   // using Google PubSub as message broker
GOOGLE_PROJECT_ID=project-order         // google projectId where the PubSub is configured
GOOGLE_SUBSCRIPTION_NAME=order-consumer // unique subscription name to identify the subscribing entity

# Optional pull flow control, applied per subscribed topic (unset or 0 = default; negative = no limit for messages/bytes)
GOOGLE_MAX_OUTSTANDING_MESSAGES=1000    // max messages held waiting for delivery to the handler, per topic (memory/goroutine bound)
GOOGLE_MAX_OUTSTANDING_BYTES=1000000000 // max total bytes of messages held waiting for delivery, per topic
GOOGLE_NUM_GOROUTINES=10                // number of StreamingPull streams per topic, not handler concurrency
```
> **Note**: these limits apply **per subscribed topic** — each topic gets its own `Receive` flow controller, so an app subscribed to N topics can hold up to N × the configured messages/bytes and open N × the streams. `GOOGLE_NUM_GOROUTINES` is the number of StreamingPull streams, not the handler concurrency; GoFr drains one message per topic at a time, so raising it does not increase throughput today. `GOOGLE_MAX_OUTSTANDING_MESSAGES` bounds how many messages the client holds waiting to be delivered to the handler (the goroutine/memory floor), not concurrent handler invocations or unacknowledged messages.

#### Docker setup
```shell
docker pull gcr.io/google.com/cloudsdktool/google-cloud-cli:emulators
docker run --name=gcloud-emulator -d -p 8086:8086 \
	gcr.io/google.com/cloudsdktool/google-cloud-cli:emulators gcloud beta emulators pubsub start --project=test123 \
	--host-port=0.0.0.0:8086
```
> **Note**: To set GOOGLE_APPLICATION_CREDENTIAL - refer {% new-tab-link title="here" href="https://cloud.google.com/docs/authentication/application-default-credentials" /%}

> **Note**: In Google PubSub only one subscription name can access one topic, framework appends the topic name and subscription name to form the
> unique subscription name on the Google client.

### MQTT

#### Configs
```dotenv
PUBSUB_BACKEND=MQTT            // using MQTT as pubsub
MQTT_HOST=localhost            // broker host URL
MQTT_PORT=1883                 // broker port
MQTT_CLIENT_ID_SUFFIX=test     // suffix to a random generated client-id(uuid v4)

#some additional configs(optional)
MQTT_PROTOCOL=tcp              // protocol for connecting to broker can be tcp, tls, ws or wss
MQTT_MESSAGE_ORDER=true  // config to maintain/retain message publish order, by default this is false
MQTT_USER=username       // authentication username
MQTT_PASSWORD=password   // authentication password 
MQTT_QOS=1               // quality of service: 0 (default), 1 or 2
MQTT_CLEAN_SESSION=false // use a persistent session, by default this is true
MQTT_CLIENT_ID=orders-1  // fixed client-id, read and required only when MQTT_CLEAN_SESSION=false
MQTT_PUBLISH_RETAINED=false  // publish with the retain flag, so the broker keeps the last message per topic for later subscribers
```
> **Note** : `MQTT_RETRIEVE_RETAINED` is deprecated. Despite its name, it sets the retain flag on every published message.
> Use `MQTT_PUBLISH_RETAINED` instead. If either key is `true`, messages are retained.
>
> A retained message is delivered to every subscriber that connects later, including a GoFr app subscribed to the same topic,
> so its handler runs on the last message again after each restart or reconnect. Keep handlers idempotent, for example by
> de-duplicating on a business key such as an order ID.
>
> Do not skip a message only because its `retained` metadata is `"true"`. By default GoFr connects with a clean session, so a message
> published while the app was down reaches it only as the retained copy, and a new instance receives a retained message it has
> never handled. Skipping it would drop that message.
>
> Turning the key off does not remove messages already retained. To remove one, publish an empty message to the topic with the
> retain flag set, for example `mosquitto_pub -t <topic> -r -n`, or `Publish` an empty message while `MQTT_PUBLISH_RETAINED=true`.
> Current subscribers receive that empty message, so handlers should ignore an empty payload.

A handler can read the message and its metadata like this:

```go
app.Subscribe("order-status", func(ctx *gofr.Context) error {
	msg, ok := ctx.Request.(*pubsub.Message)
	if !ok || len(msg.Value) == 0 {
		return nil // clearing a retained message sends an empty payload
	}

	if meta, ok := msg.MetaData.(map[string]string); ok && meta["retained"] == "true" {
		ctx.Logger.Debugf("received the retained copy of a message on %s", msg.Topic)
	}

	// handle the message idempotently, for example keyed by order ID
	return nil
})
```

> **Note** : If `MQTT_HOST` config is not provided, the application will connect to a public broker
> {% new-tab-link title="EMQX Broker" href="https://www.emqx.com/en/mqtt/public-mqtt5-broker" /%}
> and `MQTT_CLEAN_SESSION` and `MQTT_CLIENT_ID` are ignored.
>
> Do not enable `MQTT_PUBLISH_RETAINED` against this public broker: every message would stay on it.

#### Delivery guarantees

- By default (`MQTT_CLEAN_SESSION=true`) a QoS 1 or 2 message is acked to the broker as soon as it arrives, before your handler runs.
  A handler error or a crash does not lead to redelivery, so delivery is at most once from the handler's point of view.
- With `MQTT_CLEAN_SESSION=false`, a fixed `MQTT_CLIENT_ID` and `MQTT_QOS=1` or `2`, GoFr uses a persistent session and acks a message only after the handler returns nil.
  Unacked messages are redelivered when the client reconnects, including after the app restarts: GoFr holds a redelivered message until the topic is subscribed.
  MQTT 3.1.1 has no negative ack, so a failed message is retried on the next reconnect, not immediately.
  With `MQTT_QOS=0` (the default) the broker neither queues nor redelivers messages, so a persistent session has no effect and GoFr logs a warning.
- `MQTT_CLIENT_ID` is read only when `MQTT_CLEAN_SESSION=false`; with the default clean session it has no effect, so replicas that share an env keep their random client IDs.
  It must be unique per running instance, because two instances with the same ID disconnect each other.
  If `MQTT_CLEAN_SESSION=false` is set without `MQTT_CLIENT_ID`, GoFr logs an error and keeps a clean session.
- The broker queues messages for the session while the app is down. On shutdown GoFr disconnects without unsubscribing the topics of a persistent session, so the broker keeps queuing; only an explicit `Unsubscribe(topic)` removes a subscription.
- Shared subscriptions (`$share/<group>/<topic>`) work too: messages held for such a topic are matched against the topic filter after the `$share/<group>/` part.
- Acks can go out in a different order than the messages arrived, and duplicates are possible.

**A failed message stays unacked.** When a handler returns an error or panics, GoFr does not ack the message:

- The message comes back only on the next reconnect or restart, not immediately.
- The broker limits how many unacked messages it keeps in flight (about 20 by default on mosquitto). Repeated failures fill that window, and the broker then sends no new messages until the unacked ones are redelivered, so a good message can wait behind failed ones.
- Return an error only when a retry could help, such as a database that is down for a moment. For a message that can never be processed, such as a malformed payload, log it and return `nil`, so it is acked and does not use a slot.
- GoFr logs a warning, at most once a minute, when 10 or more messages were handed to your handler and not committed. A slow handler that finishes does not trigger it.
- Messages already received for a topic when `Unsubscribe` is called are not acked, so the broker sends them again on the next reconnect, and GoFr holds them until the topic is subscribed again.

> **Note**: `Unsubscribe(topic)` on the MQTT client makes a `Subscribe` call waiting on that topic return `nil, nil`.
> It does not stop a handler registered with `app.Subscribe`, because the next `Subscribe` call from its subscriber loop subscribes to the topic again.

#### Docker setup
```shell 
docker run -d \
	--name mqtt \
	-p 8883:8883 \
	-v \
	eclipse-mosquitto:latest <path-to >/mosquitto.conf:/mosquitto/config/mosquitto.conf
```
> **Note**: find the default mosquitto config file {% new-tab-link title="here" href="https://github.com/eclipse/mosquitto/blob/master/mosquitto.conf" /%}

### NATS JetStream

NATS JetStream is supported as an external PubSub provider, meaning if you're not using it, it won't be added to your binary.

**References**

https://docs.nats.io/
https://docs.nats.io/nats-concepts/jetstream
https://docs.nats.io/using-nats/developer/connecting/creds

#### Configs
```dotenv
PUBSUB_BACKEND=NATS
PUBSUB_BROKER=nats://localhost:4222
NATS_STREAM=mystream
NATS_SUBJECTS=orders.*,shipments.*
NATS_MAX_WAIT=5s
NATS_MAX_PULL_WAIT=500ms
NATS_CONSUMER=my-consumer
NATS_CREDS_FILE=/path/to/creds.json
```

#### Setup

To set up NATS JetStream, follow these steps:

1. Import the external driver for NATS JetStream:

```bash
go get gofr.dev/pkg/gofr/datasource/pubsub/nats
```

2. Use the `AddPubSub` method to add the NATS JetStream driver to your application:

```go   
app := gofr.New()

app.AddPubSub(nats.New(nats.Config{
    Server:     "nats://localhost:4222",
    Stream: nats.StreamConfig{
        Stream:   "mystream",
        Subjects: []string{"orders.*", "shipments.*"},
    },
    MaxWait:     5 * time.Second,
    MaxPullWait: 500 * time.Millisecond,
    Consumer:    "my-consumer",
    CredsFile:   "/path/to/creds.json",
}))
```

#### Docker setup
```shell
docker run -d \
	--name nats \
	-p 4222:4222 \
	-p 8222:8222 \
	-v \
	nats:2.9.16 <path-to >/nats.conf:/nats/config/nats.conf
```

#### Configuration Options

| Name | Description | Required | Default | Example |
|------|-------------|----------|---------|---------|
| `PUBSUB_BACKEND` | Set to "NATS" to use NATS JetStream as the message broker | Yes | - | `NATS` |
| `PUBSUB_BROKER` | NATS server URL | Yes | - | `nats://localhost:4222` |
| `NATS_STREAM` | Name of the NATS stream | Yes | - | `mystream` |
| `NATS_SUBJECTS` | Comma-separated list of subjects to subscribe to | Yes | - | `orders.*,shipments.*` |
| `NATS_MAX_WAIT` | Maximum wait time for batch requests. A negative value is logged as a warning and the default is used. | No | `5s` | `5s` |
| `NATS_MAX_PULL_WAIT` | Maximum wait time for individual pull requests | No | 0 | `500ms` |
| `NATS_CONSUMER` | Name of the NATS consumer | No | - | `my-consumer` |
| `NATS_CREDS_FILE` | Path to the credentials file for authentication | No | - | `/path/to/creds.json` |

`PUBSUB_BROKER` may carry credentials in the URL (for example `nats://user:password@host:4222`). In logs and in the
health check details GoFr shows the URL with the password replaced by `REDACTED` (`nats://user:REDACTED@host:4222`).
A token (`nats://token@host:4222`) is hidden whole (`nats://REDACTED@host:4222`), and so is any query string.

#### Usage

When subscribing or publishing using NATS JetStream, make sure to use the appropriate subject name that matches your stream configuration.
For more information on setting up and using NATS JetStream, refer to the official NATS documentation.

### Redis Pub/Sub

Redis Pub/Sub is a lightweight messaging system. GoFr supports two modes:
1. **Streams Mode** (Default): Uses Redis Streams for persistent messaging with consumer groups and acknowledgments.
2. **PubSub Mode**: Standard Redis Pub/Sub (fire-and-forget, no persistence).

#### Redis connection

Redis Pub/Sub uses the same Redis connection configuration as the Redis datasource (`REDIS_HOST`, `REDIS_PORT`, `REDIS_DB`, TLS, etc.).
See the config reference: `https://gofr.dev/docs/references/configs#redis`.

#### Example `.env`

```dotenv
PUBSUB_BACKEND=REDIS
REDIS_HOST=localhost
REDIS_PORT=6379
REDIS_USER=myuser
REDIS_PASSWORD=mypassword
REDIS_DB=0
REDIS_PUBSUB_DB=1
REDIS_TLS_ENABLED=true
REDIS_TLS_CA_CERT=/path/to/ca.pem
REDIS_TLS_CERT=/path/to/cert.pem
REDIS_TLS_KEY=/path/to/key.pem

# Streams mode (default) - requires consumer group
REDIS_STREAMS_CONSUMER_GROUP=my-group
REDIS_STREAMS_CONSUMER_NAME=my-consumer
REDIS_STREAMS_BLOCK_TIMEOUT=5s
REDIS_STREAMS_PEL_RATIO=0.7  # 70% PEL, 30% new messages
REDIS_STREAMS_MAXLEN=1000

# To use PubSub mode instead, set:
# REDIS_PUBSUB_MODE=pubsub
```

#### Docker setup

```shell
docker run -d \
	--name redis \
	-p 6379:6379 \
	redis:7-alpine
```

For Redis with password authentication:

```shell
docker run -d \
	--name redis \
	-p 6379:6379 \
	redis:7-alpine redis-server --requirepass mypassword
```

#### Redis configs

The following configs apply specifically to Redis Pub/Sub behavior. For base Redis connection/TLS configs, refer to
`https://gofr.dev/docs/references/configs#redis`.
{% table %}
- Name
- Description
- Default
- Example

---

- `PUBSUB_BACKEND`
- Set to `REDIS` to use Redis as the Pub/Sub backend.
- -
- `REDIS`

---

- `REDIS_PUBSUB_MODE`
- Mode: `streams` (default, at-least-once) or `pubsub` (at-most-once)
- `streams`
- `pubsub`

---

- `REDIS_STREAMS_CONSUMER_GROUP`
- Consumer group name (required in streams mode)
- -
- `mygroup`

---

- `REDIS_STREAMS_CONSUMER_NAME`
- Consumer name (optional; auto-generated if empty)
- -
- `consumer-1`

---

- `REDIS_STREAMS_BLOCK_TIMEOUT`
- Blocking timeout for stream reads. Lower values (1s-2s) = faster detection, higher CPU. Higher values (10s-30s) = lower CPU, higher latency.
- `5s`
- `2s` or `30s`

> **Important**: If `REDIS_STREAMS_CONSUMER_GROUP` is empty or not provided, an error will occur when attempting to subscribe. However, publishing will work correctly without it.

---

- `REDIS_STREAMS_PEL_RATIO`
- Ratio of PEL (pending) messages to read vs new messages (0.0-1.0). Ratio determines initial PEL allocation; all remaining capacity is always filled with new messages.
- `0.7`
- `0.5` or `0.8`

---

- `REDIS_STREAMS_MAXLEN`
- Max stream length for trimming (approximate). Set to `0` for unlimited.
- `0` (unlimited)
- `10000`

---

- `REDIS_PUBSUB_DB`
- Redis DB for Pub/Sub operations. Keep different from `REDIS_DB` when using migrations + streams mode.
- `15`
- `1`

---

- `REDIS_PUBSUB_BUFFER_SIZE`
- Message buffer size
- `100`
- `1000`

---

- `REDIS_PUBSUB_QUERY_TIMEOUT`
- Timeout for Query operations
- `5s`
- `30s`

---

- `REDIS_PUBSUB_QUERY_LIMIT`
- Message limit for Query operations
- `10`
- `50`

{% /table %}

For Redis with TLS:

```shell
docker run -d \
	--name redis \
	-p 6379:6379 \
	-v /path/to/certs:/tls \
	redis:7-alpine redis-server \
	--tls-port 6380 \
	--port 0 \
	--tls-cert-file /tls/redis.crt \
	--tls-key-file /tls/redis.key \
	--tls-ca-cert-file /tls/ca.crt
```

> **Note**: Topics are auto-created on first publish. When using GoFr migrations with Streams mode, keep `REDIS_DB` and `REDIS_PUBSUB_DB` separate (defaults: 0 and 15). For `REDIS_STREAMS_BLOCK_TIMEOUT`: use 1s-2s for real-time or 10s-30s for batch processing.

### Azure Event Hubs
GoFr supports Event Hubs starting gofr version v1.22.0.

While subscribing gofr reads from all the partitions of the consumer group provided in the configuration reducing hassle to manage them.

#### Setup

Azure Event Hubs is supported as an external PubSub provider such that if you are not using it, it doesn't get added in your binary.

Import the external driver for `eventhub` using the following command.

```bash
go get gofr.dev/pkg/gofr/datasource/pubsub/eventhub
```

Use the `AddPubSub` method of GoFr's app to connect

**Example**
```go
app := gofr.New()
    
    app.AddPubSub(eventhub.New(eventhub.Config{
       ConnectionString:          "Endpoint=sb://gofr-dev.servicebus.windows.net/;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=<key>",
       ContainerConnectionString: "DefaultEndpointsProtocol=https;AccountName=gofrdev;AccountKey=<key>;EndpointSuffix=core.windows.net",
       StorageServiceURL:         "https://gofrdev.windows.net/",
       StorageContainerName:      "test",
       EventhubName:              "test1",
       ConsumerGroup:             "$Default",
    }))
```

While subscribing/publishing from Event Hubs make sure to keep the topic-name same as event-hub name.

#### Configs

1. To set up Azure Event Hubs refer the following [documentation](https://learn.microsoft.com/en-us/azure/event-hubs/event-hubs-create).

2. As GoFr manages reading from all the partitions it needs to store the information about what has been read and what is left for that GoFr uses Azure Container which can be setup from the following [documentation](https://learn.microsoft.com/en-us/azure/storage/blobs/blob-containers-portal).

##### Mandatory Configs Configuration Map
{% table %}
- ConnectionString
- [connection-string-primary-key](https://learn.microsoft.com/en-us/azure/event-hubs/event-hubs-get-connection-string)

---

- ContainerConnectionString
- [ConnectionString](https://learn.microsoft.com/en-us/azure/storage/common/storage-account-keys-manage?toc=%2Fazure%2Fstorage%2Fblobs%2Ftoc.json&bc=%2Fazure%2Fstorage%2Fblobs%2Fbreadcrumb%2Ftoc.json&tabs=azure-portal#view-account-access-keys)


---

- StorageServiceURL
- [Blob Service URL](https://learn.microsoft.com/en-us/azure/storage/common/storage-account-get-info?tabs=portal#get-service-endpoints-for-the-storage-account)

---

- StorageContainerName
- [Container Name](https://learn.microsoft.com/en-us/azure/storage/blobs/blob-containers-portal#create-a-container)

---

- EventhubName
- [Eventhub](https://learn.microsoft.com/en-us/azure/event-hubs/event-hubs-create#create-an-event-hub)

{% /table %}


### Amazon SQS

GoFr supports Amazon Simple Queue Service (SQS) as an external PubSub provider. SQS is a fully managed message queuing service that enables you to decouple and scale microservices, distributed systems, and serverless applications.

#### Setup
Import the external driver for `sqs` using the following command.

```bash
go get gofr.dev/pkg/gofr/datasource/pubsub/sqs
```

Use the `AddPubSub` method of GoFr's app to connect.

**Example**
```go
package main

import (
    "gofr.dev/pkg/gofr"
    "gofr.dev/pkg/gofr/datasource/pubsub/sqs"
)

func main() {
    app := gofr.New()

    app.AddPubSub(sqs.New(&sqs.Config{
        Region:          "us-east-1",
        AccessKeyID:     "your-access-key-id",     // optional if using IAM roles
        SecretAccessKey: "your-secret-access-key", // optional if using IAM roles
        // Endpoint:     "http://localhost:4566", // optional: for LocalStack
    }))

    app.Run()
}
```

> **Note**: When using IAM roles (e.g., on EC2 or ECS), you can omit `AccessKeyID` and `SecretAccessKey`. The SDK will automatically use the instance's IAM role credentials.

#### Configs

{% table %}
- Name
- Description
- Required
- Default
- Example

---

- `Region`
- AWS region where the SQS queue is located.
- Yes
- -
- `us-east-1`

---

- `AccessKeyID`
- AWS access key ID for authentication.
- No
- Uses default credential chain
- `AKIAIOSFODNN7EXAMPLE`

---

- `SecretAccessKey`
- AWS secret access key for authentication.
- No
- Uses default credential chain
- `wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`

---

- `SessionToken`
- AWS session token for temporary credentials.
- No
- -
- `FwoGZXIvYXdzE...`

---

- `Endpoint`
- Custom endpoint URL for SQS. Useful for local development with LocalStack.
- No
- AWS default endpoint
- `http://localhost:4566`

{% /table %}

> **Note**: SQS queues must be created before publishing or subscribing. Use AWS CLI, AWS Console, or the `CreateTopic` method in migrations to create queues programmatically. GoFr supports Standard Queues by default—FIFO queues are not currently supported. Advanced features like Dead Letter Queues (DLQ) and Broadcast (SNS) can be configured at the infrastructure level.

> **Note**: `Query` on SQS receives messages without deleting them. They become visible to subscribers again after about one second, but each message `Query` returns counts as one receive: on a queue with a dead-letter redrive policy, repeated `Query` calls can move a message to the dead-letter queue before any subscriber handles it.

#### LocalStack setup (local development)

[LocalStack](https://localstack.cloud/) emulates AWS services locally, making it ideal for development and testing without an AWS account.

```shell
docker run -d \
	--name localstack \
	-p 4566:4566 \
	-e SERVICES=sqs \
	localstack/localstack:latest
```

After LocalStack is running, create queues using the AWS CLI:

```shell
aws --endpoint-url=http://localhost:4566 --region us-east-1 \
	sqs create-queue --queue-name order-logs

aws --endpoint-url=http://localhost:4566 --region us-east-1 \
	sqs create-queue --queue-name products
```

When using LocalStack, set the `Endpoint` field in `sqs.Config` to point at LocalStack and use dummy credentials:

```go
app.AddPubSub(sqs.New(&sqs.Config{
    Region:          "us-east-1",
    Endpoint:        "http://localhost:4566",
    AccessKeyID:     "test",
    SecretAccessKey: "test",
}))
```


## Subscribing
Adding a subscriber is similar to adding an HTTP handler, which makes it easier to develop scalable applications,
as it decoupled from the Sender/Publisher.
Users can define a subscriber handler and do the message processing and
use `app.Subscribe` to inject the handler into the application.
This is inversion of control pattern, which lets the control stay with the framework and eases the development
and debugging process.

The subscriber handler has the following signature.
```go
func (ctx *gofr.Context) error
```

`Subscribe` method of GoFr App will continuously read a message from the configured `PUBSUB_BACKEND` which
can be `KAFKA`, `GOOGLE`, `MQTT`, `NATS`, `REDIS`, or `AZURE_EVENTHUB`. For external providers like NATS JetStream, Azure Event Hubs, and Amazon SQS, use `app.AddPubSub()` instead. These can be configured in the configs folder under `.env`

> The returned error determines which messages are to be committed and which ones are to be consumed again. For MQTT this holds only with a persistent session (`MQTT_CLEAN_SESSION=false`), see [MQTT delivery guarantees](#delivery-guarantees).

```go
// First argument is the `topic name` followed by a handler which would process the 
// published messages continuously and asynchronously.
app.Subscribe("order-status", func(ctx *gofr.Context)error{
    // Handle the pub-sub message here
})
```

The context `ctx` provides user with the following methods:

* `Bind()` - Binds the message value to a given data type. Message can be converted to `struct`, `map[string]any`, `int`, `bool`, `float64` and `string` types.
* `Param(p string)/PathParam(p string)` - Returns the topic when the same is passed as param.


### Example
```go
package main

import (
	"gofr.dev/pkg/gofr"
)

func main() {
	app := gofr.New()

	app.Subscribe("order-status", func(c *gofr.Context) error {
		var orderStatus struct {
			OrderId string `json:"orderId"`
			Status  string `json:"status"`
		}

		err := c.Bind(&orderStatus)
		if err != nil {
			c.Logger.Error(err)

			// returning nil here as we would like to ignore the
			// incompatible message and continue reading forward
			return nil
		}

		c.Logger.Info("Received order ", orderStatus)

		return nil
	})

	app.Run()
}
```

## Publishing
The publishing of message is advised to done at the point where the message is being generated.
To facilitate this, user can access the publishing interface from `gofr Context(ctx)` to publish messages.

```go
ctx.GetPublisher().Publish(ctx, "topic", msg)
```

Users can provide the topic to which the message is to be published.
GoFr also supports multiple topic publishing.
This is beneficial as applications may need to send multiple kinds of messages in multiple topics.

### Example
```go
package main

import (
	"encoding/json"

	"gofr.dev/pkg/gofr"
)

func main() {
	app := gofr.New()

	app.POST("/publish-order", order)

	app.Run()
}

func order(ctx *gofr.Context) (any, error) {
	type orderStatus struct {
		OrderId string `json:"orderId"`
		Status  string `json:"status"`
	}

	var data orderStatus

	err := ctx.Bind(&data)
	if err != nil {
		return nil, err
	}

	msg, _ := json.Marshal(data)

	err = ctx.GetPublisher().Publish(ctx, "order-logs", msg)
	if err != nil {
		return nil, err
	}

	return "Published", nil
}
```
> #### Check out the following examples on how to publish/subscribe to given topics:
> ##### [Subscribing Topics](https://github.com/gofr-dev/gofr/blob/main/examples/using-subscriber/main.go)
> ##### [Publishing Topics](https://github.com/gofr-dev/gofr/blob/main/examples/using-publisher/main.go)

## Distributed Tracing

GoFr automatically traces every publish and subscribe call across Kafka, NATS JetStream, Google Pub/Sub, Amazon SQS and MQTT. **No user code is required**: as long as `TRACE_EXPORTER` is configured (see {% new-tab-link newtab=false title="Observability → Tracing" href="/docs/quick-start/observability#tracing" /%}), the framework wires everything in.

### How it works

When you call `ctx.GetPublisher().Publish(ctx, topic, msg)`, GoFr:

1. Starts a span named `<backend>-publish` (for example `kafka-publish`) with `SpanKind=Producer` and attributes `messaging.system`, `messaging.destination.name`, `messaging.operation=publish`.
2. Injects the current trace context into the outgoing message using the W3C Trace Context propagator. For Kafka this rides in message headers; for Google Pub/Sub and SQS in message attributes; for NATS in message headers; and so on.

When the message is delivered to a subscriber registered with `app.Subscribe(topic, handler)`, GoFr:

1. Extracts the producer's trace context from the incoming message.
2. Starts a span named `<backend>-subscribe` with `SpanKind=Consumer`, **as a child of the producer's span**. This means the consumer span shares the same `TraceID` as the publisher and lists the publisher's span as its parent.
3. Also attaches an OpenTelemetry **span link** to the producer span. The link preserves fan-out semantics — a single message may be consumed by multiple consumer groups — for tools that surface them (Jaeger, Tempo, etc.).

The result is that an end-to-end flow such as `HTTP → publish → subscribe → publish → subscribe` shows up as **one connected trace** in any tracing UI, with the full waterfall visible:

```text
[api-gateway          ] POST /order         (root)
[api-gateway          ] kafka-publish       child of POST /order
[order-service        ] kafka-subscribe     child of api-gateway's publish   [+1 link]
[order-service        ] kafka-publish       child of order-service's subscribe
[notification-service ] kafka-subscribe     child of order-service's publish [+1 link]
```

### MQTT

MQTT is traced too, but it cannot join the two ends into one trace, and the difference is worth knowing before you go looking for a broken exporter.

The backends above all have a slot on the wire for the W3C `traceparent` — Kafka and NATS headers, SQS and Google Pub/Sub message attributes. An MQTT 3.1.1 PUBLISH packet has only a topic, a QoS, a retain flag and a payload, and `paho.mqtt.golang` (the client GoFr uses) does not implement MQTT 5 user properties. There is nowhere to put it. Carrying it in the payload instead would corrupt the message for every non-GoFr subscriber on the topic, so GoFr does not.

So `mqtt-publish` and `mqtt-subscribe` each carry `SpanKind`, `messaging.system`, `messaging.destination.name` and `messaging.operation` exactly as the others do, and each sits in the trace of the request that called it — but the consumer span links to no producer, and the two are separate traces. To follow a message across an MQTT broker, correlate on your own message identifier at the application level.

### Sampling and scale

GoFr's tracer uses `ParentBased(TraceIDRatioBased(TRACER_RATIO))` (see `pkg/gofr/otel.go`). Because the consumer span inherits the producer's sampling decision, head-based sampling via `TRACER_RATIO` is consistent across the entire chain — if the producer is sampled out, every downstream consumer span is dropped at creation as well.

For high-throughput pipelines, set `TRACER_RATIO` below `1.0` (for example `0.1` for 10% sampling) to keep trace volume manageable. For very long-lived async sagas (where one trace stays open for hours), prefer tail-based sampling at the OpenTelemetry Collector tier.

> [!NOTE]
> Distributed tracing for pub/sub is fully transparent — the existing examples in {% new-tab-link title="examples/using-publisher" href="https://github.com/gofr-dev/gofr/tree/main/examples/using-publisher" /%} and {% new-tab-link title="examples/using-subscriber" href="https://github.com/gofr-dev/gofr/tree/main/examples/using-subscriber" /%} already produce connected traces without any tracing-specific code.