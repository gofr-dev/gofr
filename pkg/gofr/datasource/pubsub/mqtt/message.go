package mqtt

import (
	"sync"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type message struct {
	msg mqtt.Message

	// set with a persistent session, to count the message until it is committed
	tracker *unackedTracker
	gen     int
	once    sync.Once
}

func (m *message) Commit() {
	m.msg.Ack()

	if m.tracker != nil {
		m.once.Do(func() { m.tracker.committed(m.gen) })
	}
}

// track counts the message as handed to the app and not yet committed.
func (m *message) track(t *unackedTracker) {
	m.tracker = t
	m.gen = t.handedOut()
}
