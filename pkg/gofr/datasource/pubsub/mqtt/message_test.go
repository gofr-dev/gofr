package mqtt

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ackCountingMessage counts Ack calls on the wrapped mockMessage.
type ackCountingMessage struct {
	mockMessage
	acks *int
}

func (a ackCountingMessage) Ack() {
	*a.acks++
}

func newAckCountingMessage(acks *int) ackCountingMessage {
	return ackCountingMessage{mockMessage: mockMessage{topic: "test/topic", payload: "p", qos: 1}, acks: acks}
}

func TestMessage_CommitAcks(t *testing.T) {
	acks := 0
	m := message{msg: newAckCountingMessage(&acks)}

	m.Commit()

	assert.Equal(t, 1, acks)
}

type mockMessage struct {
	duplicate bool
	qos       byte
	retained  bool
	topic     string
	messageID int
	payload   string
}

func (m mockMessage) Duplicate() bool {
	return m.duplicate
}

func (m mockMessage) Qos() byte {
	return m.qos
}

func (m mockMessage) Retained() bool {
	return m.retained
}

func (m mockMessage) Topic() string {
	return m.topic
}

func (m mockMessage) MessageID() uint16 {
	if m.messageID < 0 || m.messageID > int(^uint16(0)) {
		return 0
	}

	return uint16(m.messageID)
}

func (m mockMessage) Payload() []byte {
	return []byte(m.payload)
}

func (mockMessage) Ack() {
}
