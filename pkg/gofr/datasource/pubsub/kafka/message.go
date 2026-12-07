package kafka

import (
	"context"

	"github.com/segmentio/kafka-go"

	"gofr.dev/pkg/gofr/datasource/pubsub"
)

type kafkaMessage struct {
	msg    *kafka.Message
	reader Reader
	logger pubsub.Logger

	// client, topic and joins let Redeliver hand the message back to the client, so that the next Subscribe on
	// topic returns it again. joins is the reader's group join count when the message was fetched.
	client *kafkaClient
	topic  string
	joins  int64
}

func newKafkaMessage(msg *kafka.Message, reader Reader, logger pubsub.Logger) *kafkaMessage {
	return &kafkaMessage{
		msg:    msg,
		reader: reader,
		logger: logger,
	}
}

func (kmsg *kafkaMessage) Commit() {
	if kmsg.reader != nil {
		err := kmsg.reader.CommitMessages(context.Background(), *kmsg.msg)
		if err != nil {
			kmsg.logger.Errorf("unable to commit message on kafka")
		}
	}
}

// Redeliver makes the consumer deliver this message again. The reader has already fetched past it, and commits
// are cumulative, so the next successful message would otherwise commit past it. Redeliver commits the message's
// own offset as the group's position (CommitMessages stores Offset+1), so a restart resumes at it, and hands the
// message back to the client, which returns it from the next Subscribe without leaving the consumer group.
func (kmsg *kafkaMessage) Redeliver() {
	if kmsg.reader == nil {
		return
	}

	rewind := kafka.Message{Topic: kmsg.msg.Topic, Partition: kmsg.msg.Partition, Offset: kmsg.msg.Offset - 1}

	if err := kmsg.reader.CommitMessages(context.Background(), rewind); err != nil {
		kmsg.logger.Errorf("unable to reset the kafka offset to redeliver the message: %v", err)
	}

	if kmsg.client != nil {
		kmsg.client.holdForRetry(kmsg.topic, heldMessage{msg: kmsg.msg, joins: kmsg.joins})
	}
}
