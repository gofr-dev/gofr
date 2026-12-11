package mqtt

import (
	"strings"
	"sync"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// maxPendingMessages caps what is held for topics nobody has subscribed to yet. The broker's in-flight
// window already limits unacked QoS 1/2 messages; this guards against QoS 0 ones piling up.
const maxPendingMessages = 1000

// pendingMessages holds messages that paho delivers before Subscribe has registered a route for their
// topic. With a persistent session the broker sends queued and unacked messages right after CONNACK,
// before the application calls Subscribe. paho drops a message with no route and does not ack it, and a
// dropped message keeps its broker in-flight slot, so the broker eventually stops sending. They are held
// here, unacked, until Subscribe takes them.
//
// It has its own lock, never the MQTT one: Subscribe holds that one while it waits for the broker, and
// paho may run this handler in the goroutine that processes the broker's reply.
type pendingMessages struct {
	mu   sync.Mutex
	msgs []mqtt.Message
	logf func(format string, args ...any)
}

func newPendingMessages(logf func(format string, args ...any)) *pendingMessages {
	return &pendingMessages{logf: logf}
}

// handler is installed as paho's default publish handler.
func (p *pendingMessages) handler(_ mqtt.Client, msg mqtt.Message) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.msgs) >= maxPendingMessages {
		p.logf("dropping MQTT message on topic '%s': no subscription and %d messages already held", msg.Topic(), len(p.msgs))

		return
	}

	p.msgs = append(p.msgs, msg)
}

// take removes and returns the held messages whose topic matches the subscription filter.
func (p *pendingMessages) take(filter string) []mqtt.Message {
	p.mu.Lock()
	defer p.mu.Unlock()

	var matched []mqtt.Message

	rest := make([]mqtt.Message, 0, len(p.msgs))

	for _, msg := range p.msgs {
		if topicMatches(filter, msg.Topic()) {
			matched = append(matched, msg)
		} else {
			rest = append(rest, msg)
		}
	}

	p.msgs = rest

	return matched
}

// topicMatches reports whether an MQTT topic filter, with the + and # wildcards, matches a topic name.
func topicMatches(filter, topic string) bool {
	fp := strings.Split(filter, "/")
	tp := strings.Split(topic, "/")

	for i, f := range fp {
		if f == "#" {
			return true
		}

		if i >= len(tp) {
			return false
		}

		if f != "+" && f != tp[i] {
			return false
		}
	}

	return len(fp) == len(tp)
}
