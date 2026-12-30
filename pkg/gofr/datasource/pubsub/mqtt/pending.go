package mqtt

import (
	"strings"
	"sync"
	"time"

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

	filter = stripSharePrefix(filter)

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

	// A filter that starts with a wildcard never matches a topic that starts with $ (MQTT 3.1.1, 4.7.2).
	if strings.HasPrefix(topic, "$") && (fp[0] == "+" || fp[0] == "#") {
		return false
	}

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

// stripSharePrefix turns a shared subscription filter, $share/<group>/<filter>, into the filter that
// is matched against topic names.
func stripSharePrefix(filter string) string {
	rest, ok := strings.CutPrefix(filter, "$share/")
	if !ok {
		return filter
	}

	if _, topicFilter, found := strings.Cut(rest, "/"); found {
		return topicFilter
	}

	return filter
}

const (
	// unackedWarnThreshold is half of mosquitto's default of 20 unacked messages in flight. The app
	// handles a topic's messages one at a time, so only failed (never committed) ones can reach it.
	unackedWarnThreshold = 10
	unackedWarnInterval  = time.Minute
)

// unackedTracker counts the messages handed to the app that were not committed. A failed handler never
// commits, and once the broker's in-flight window is full of such messages it stops sending.
type unackedTracker struct {
	mu       sync.Mutex
	count    int
	gen      int
	lastWarn time.Time
	logf     func(format string, args ...any)
	now      func() time.Time
}

func newUnackedTracker(logf func(format string, args ...any)) *unackedTracker {
	return &unackedTracker{logf: logf, now: time.Now}
}

// handedOut counts a message and returns the generation to pass to committed.
func (u *unackedTracker) handedOut() int {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.count++

	if u.count >= unackedWarnThreshold && u.now().Sub(u.lastWarn) >= unackedWarnInterval {
		u.lastWarn = u.now()
		u.logf("%d MQTT messages were handed to the app and not committed: a handler returned an error or panicked. "+
			"The broker redelivers them only after a reconnect or restart, and stops sending new messages "+
			"when too many are unacked", u.count)
	}

	return u.gen
}

func (u *unackedTracker) committed(gen int) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if gen == u.gen && u.count > 0 {
		u.count--
	}
}

// reset forgets the count on a reconnect: the broker redelivers every unacked message then, and they are
// counted again when handed out.
func (u *unackedTracker) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.count = 0
	u.gen++
}
