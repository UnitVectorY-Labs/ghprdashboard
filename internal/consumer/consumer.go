// Package consumer provides the dedicated, bounded Pub/Sub ingestion process.
package consumer

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"cloud.google.com/go/pubsub"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/events"
)

// Applier persists decoded webhook events into durable storage.
type Applier interface {
	Apply(ctx context.Context, ev *events.Event) (bool, error)
}

// Run subscribes to the configured Pub/Sub subscription and applies incoming webhook events
// until ctx is canceled.
func Run(ctx context.Context, projectID, subscriptionID string, applier Applier, logger *slog.Logger) error {
	if projectID == "" || subscriptionID == "" {
		return errors.New("Pub/Sub project and subscription are required")
	}
	if applier == nil {
		return errors.New("event applier is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	client, err := pubsub.NewClient(ctx, projectID)
	if err != nil {
		return errors.New("cannot initialize Pub/Sub client")
	}
	defer client.Close()

	sub := client.Subscription(subscriptionID)
	sub.ReceiveSettings.NumGoroutines = 1
	sub.ReceiveSettings.MaxOutstandingMessages = 8
	sub.ReceiveSettings.MaxOutstandingBytes = 32 << 20

	// Keep one decompression workspace while allowing database commits and
	// acknowledgement delivery to overlap across independent messages.
	var decodeMu sync.Mutex
	return sub.Receive(ctx, func(ctx context.Context, message *pubsub.Message) {
		decodeMu.Lock()
		ev, err := events.Decode(message.Attributes, message.Data)
		decodeMu.Unlock()
		if err != nil {
			if errors.Is(err, events.ErrUnsupportedEvent) {
				logger.Debug("ignoring unsupported webhook event",
					"message_id", message.ID,
					"gh_event", message.Attributes["gh_event"],
				)
				message.Ack()
				return
			}
			// Invalid deliveries are retained for recovery; operators can correct
			// the receiver/configuration or add a dead-letter policy as needed.
			logger.Warn("invalid webhook; retrying",
				"message_id", message.ID,
				"reason", err.Error(),
			)
			message.Nack()
			return
		}
		applied, err := persist(ctx, ev, applier, message.Ack, message.Nack)
		if err != nil {
			logger.Error("webhook persistence failed; retrying", "message_id", message.ID)
			return
		}
		logger.Debug("webhook committed",
			"message_id", message.ID,
			"event", ev.EventType,
			"applied", applied,
			"age_ms", time.Since(message.PublishTime).Milliseconds(),
		)
	})
}

// Stopping Receive cancels callback contexts. Give an accepted event a bounded
// opportunity to commit anyway, leaving time in the process shutdown window
// for Receive to flush acknowledgements and close its client.
func persist(ctx context.Context, ev *events.Event, applier Applier, ack, nack func()) (bool, error) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	applied, err := applier.Apply(writeCtx, ev)
	if err != nil {
		nack()
		return false, err
	}
	ack()
	return applied, nil
}
