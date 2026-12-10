package google

import (
	"context"
	"errors"
	"time"

	"google.golang.org/api/iterator"

	"gofr.dev/pkg/gofr/datasource"
)

func (g *googleClient) Health() (health datasource.Health) {
	health.Details = make(map[string]any)

	var writerStatus, readerStatus string

	health.Status = datasource.StatusUp
	health.Details["projectID"] = g.Config.ProjectID
	health.Details["backend"] = "GOOGLE"

	c := g.getClient()
	if c == nil {
		health.Status = datasource.StatusDown
		health.Details["error"] = errClientNotConnected.Error()

		return health
	}

	writerStatus, health.Details["writers"] = g.getWriterDetails(c)
	readerStatus, health.Details["readers"] = g.getReaderDetails(c)

	if readerStatus == datasource.StatusDown || writerStatus == datasource.StatusDown {
		health.Status = datasource.StatusDown
	}

	return health
}

//nolint:dupl // getWriterDetails provides the publishing details for current google publishers.
func (*googleClient) getWriterDetails(c Client) (status string, details map[string]any) {
	const contextTimeoutDuration = 50

	status = datasource.StatusUp

	ctx, cancel := context.WithTimeout(context.Background(), contextTimeoutDuration*time.Millisecond)
	defer cancel()

	it := c.Topics(ctx)

	details = make(map[string]any)

	for {
		topic, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}

		if err != nil {
			status = datasource.StatusDown

			break
		}

		if topic != nil {
			details[topic.ID()] = topic
		}
	}

	return status, details
}

//nolint:dupl // getReaderDetails provides the subscription details for current google subscriptions.
func (*googleClient) getReaderDetails(c Client) (status string, details map[string]any) {
	const contextTimeoutDuration = 50

	status = datasource.StatusUp

	ctx, cancel := context.WithTimeout(context.Background(), contextTimeoutDuration*time.Millisecond)
	defer cancel()

	subIt := c.Subscriptions(ctx)

	details = make(map[string]any)

	for {
		subscription, err := subIt.Next()
		if errors.Is(err, iterator.Done) {
			break
		}

		if err != nil {
			status = datasource.StatusDown

			break
		}

		if subscription != nil {
			details[subscription.ID()] = subscription
		}
	}

	return status, details
}
