package google

import (
	"bytes"
	"context"
	"errors"
	"time"

	gcPubSub "cloud.google.com/go/pubsub" //nolint:staticcheck // pubsub v1 is deprecated in favor of v2; the migration is a separate change
	"google.golang.org/api/iterator"
)

func (g *googleClient) isConnected() bool {
	c := g.getClient()
	if c == nil {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRetryInterval)
	defer cancel()

	it := c.Topics(ctx)
	_, err := it.Next()

	return err == nil || errors.Is(err, iterator.Done)
}

func validateConfigs(conf *Config) error {
	if conf.ProjectID == "" {
		return errProjectIDNotProvided
	}

	if conf.SubscriptionName == "" {
		return errSubscriptionNotProvided
	}

	return nil
}

func parseQueryArgs(args ...any) (timeout time.Duration, limit int) {
	timeout = defaultQueryTimeout
	limit = defaultMessageLimit

	if len(args) > 1 {
		if val, ok := args[1].(int); ok {
			limit = val
		}
	}

	return timeout, limit
}

func (g *googleClient) getQuerySubscription(ctx context.Context, topic *gcPubSub.Topic) (*gcPubSub.Subscription, error) {
	c := g.getClient()
	if c == nil {
		return nil, errClientNotConnected
	}

	subName := g.SubscriptionName + "-query-" + topic.ID()
	subscription := c.Subscription(subName)

	exists, err := subscription.Exists(ctx)
	if err != nil {
		return nil, err
	}

	if !exists {
		subscription, err = c.CreateSubscription(ctx, subName, gcPubSub.SubscriptionConfig{
			Topic: topic,
		})
		if err != nil {
			return nil, err
		}
	}

	return subscription, nil
}

func (g *googleClient) collectMessages(ctx context.Context, msgChan <-chan []byte, limit int) []byte {
	var result bytes.Buffer

	collected := 0

	for limit <= 0 || collected < limit {
		select {
		case msg, ok := <-msgChan:
			if !ok {
				g.logger.Debugf("Query: message channel closed, collected %d messages", collected)

				return result.Bytes()
			}

			if result.Len() > 0 {
				result.WriteByte('\n')
			}

			result.Write(msg)

			collected++

			g.logger.Debugf("Query: collected message %d", collected)

		case <-ctx.Done():
			return result.Bytes()
		}
	}

	return result.Bytes()
}
