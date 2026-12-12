package consumer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/pubsub"
	"cloud.google.com/go/pubsub/pstest"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/events"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
)

const samplePRPayload = `{"action":"opened","number":101,"repository":{"full_name":"org/repo","private":false,"default_branch":"main"},"pull_request":{"number":101,"title":"Fix bug","html_url":"https://github.com/org/repo/pull/101","state":"open","draft":false,"user":{"login":"author","type":"User"},"head":{"ref":"fix","sha":"deadbeef"},"base":{"ref":"main"},"labels":[{"name":"bug"}],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:01:00Z"}}`

func waitUntil(t *testing.T, ctx context.Context, reason string, check func() bool) {
	t.Helper()
	timer := time.NewTicker(20 * time.Millisecond)
	defer timer.Stop()
	for {
		if check() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(reason)
		case <-timer.C:
		}
	}
}

func messageWasNacked(srv *pstest.Server, id string) bool {
	m := srv.Message(id)
	if m == nil {
		return false
	}
	for _, ack := range m.Modacks {
		if ack.AckDeadline == 0 {
			return true
		}
	}
	return false
}

// TestSubscriberWithEmulator exercises the Pub/Sub consumer end-to-end against an
// in-process pstest emulator without requiring PostgreSQL or Google credentials.
func TestSubscriberWithEmulator(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	emulator := pstest.NewServer()
	defer emulator.Close()
	t.Setenv("PUBSUB_EMULATOR_HOST", emulator.Addr)

	client, err := pubsub.NewClient(ctx, "ghprdashboard-test")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	topic, err := client.CreateTopic(ctx, "pr-events")
	if err != nil {
		t.Fatal(err)
	}
	defer topic.Stop()

	sub, err := client.CreateSubscription(ctx, "pr-events-sub", pubsub.SubscriptionConfig{
		Topic:       topic,
		AckDeadline: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	var failApply atomic.Bool
	failApply.Store(true)
	var mu sync.Mutex
	seen := make(map[string]int)

	applier := applierFunc(func(_ context.Context, ev *events.Event) (bool, error) {
		if failApply.Load() {
			return false, errors.New("temporary db outage")
		}
		mu.Lock()
		seen[ev.DeliveryID]++
		mu.Unlock()
		return true, nil
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- Run(runCtx, "ghprdashboard-test", sub.ID(), applier, logger)
	}()

	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()

	compressed := encoder.EncodeAll([]byte(samplePRPayload), nil)
	id := emulator.Publish(topic.String(), compressed, map[string]string{
		"gh_event":    "pull_request",
		"gh_delivery": "emulator-retry-1",
		"compression": "zstd",
	})

	waitUntil(t, ctx, "subscriber did not NACK when applier failed", func() bool {
		return messageWasNacked(emulator, id)
	})
	if emulator.Message(id).Acks != 0 {
		t.Fatal("acknowledged before persistence succeeded")
	}

	// Recover applier and verify message is retried and acknowledged.
	failApply.Store(false)
	waitUntil(t, ctx, "subscriber did not ACK after applier recovered", func() bool {
		return emulator.Message(id).Acks > 0
	})
	mu.Lock()
	count := seen["emulator-retry-1"]
	mu.Unlock()
	if count == 0 {
		t.Fatal("expected delivery to be applied")
	}

	// Unsupported event type must be ACKed without calling applier.
	unsupportedID := emulator.Publish(topic.String(), []byte(`{"ref":"refs/heads/main"}`), map[string]string{
		"gh_event":    "push",
		"gh_delivery": "emulator-unsupported",
	})
	waitUntil(t, ctx, "unsupported event was not ACKed", func() bool {
		m := emulator.Message(unsupportedID)
		return m != nil && m.Acks > 0
	})
	mu.Lock()
	unsupportedSeen := seen["emulator-unsupported"]
	mu.Unlock()
	if unsupportedSeen != 0 {
		t.Fatal("unsupported event should not reach applier")
	}

	// Invalid payload must be NACKed and never ACKed.
	badID := emulator.Publish(topic.String(), []byte("not-valid-json"), map[string]string{
		"gh_event":    "pull_request",
		"gh_delivery": "emulator-bad",
	})
	waitUntil(t, ctx, "invalid payload was not NACKed", func() bool {
		return messageWasNacked(emulator, badID)
	})
	if emulator.Message(badID).Acks != 0 {
		t.Fatal("invalid payload was silently acknowledged")
	}

	// Batch of 32 events must drain within 5 seconds.
	batchStarted := time.Now()
	batchIDs := make([]string, 32)
	for i := range batchIDs {
		batchIDs[i] = emulator.Publish(topic.String(), compressed, map[string]string{
			"gh_event":    "pull_request",
			"gh_delivery": fmt.Sprintf("emulator-batch-%d", i),
			"compression": "zstd",
		})
	}
	waitUntil(t, ctx, "32-event batch was not acknowledged before deadline", func() bool {
		for _, batchID := range batchIDs {
			if m := emulator.Message(batchID); m == nil || m.Acks == 0 {
				return false
			}
		}
		return true
	})
	if elapsed := time.Since(batchStarted); elapsed > 5*time.Second {
		t.Fatalf("32-event batch took %s; expected <= 5s", elapsed)
	}

	stop()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("subscriber failed to stop")
	}
}

// TestSubscriberRetriesThenAcknowledgesCommittedState exercises the full Pub/Sub emulator
// and PostgreSQL store in an isolated schema within localhost/ghprdashboard_test.
func TestSubscriberRetriesThenAcknowledgesCommittedState(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated localhost ghprdashboard_test PostgreSQL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") || u.Path != "/ghprdashboard_test" {
		t.Fatal("requires localhost/ghprdashboard_test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	schema := fmt.Sprintf("consumer_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") }()

	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()

	db, err := store.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	emulator := pstest.NewServer()
	defer emulator.Close()
	t.Setenv("PUBSUB_EMULATOR_HOST", emulator.Addr)

	client, err := pubsub.NewClient(ctx, "ghprdashboard-test")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	topic, err := client.CreateTopic(ctx, "dashboard-test")
	if err != nil {
		t.Fatal(err)
	}
	defer topic.Stop()

	sub, err := client.CreateSubscription(ctx, "dashboard-test", pubsub.SubscriptionConfig{
		Topic:       topic,
		AckDeadline: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- Run(runCtx, "ghprdashboard-test", sub.ID(), db, logger)
	}()

	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()

	compressed := encoder.EncodeAll([]byte(samplePRPayload), nil)
	id := emulator.Publish(topic.String(), compressed, map[string]string{
		"gh_event":    "pull_request",
		"gh_delivery": "integration-valid",
		"compression": "zstd",
	})

	waitUntil(t, ctx, "subscriber failed to NACK unavailable database schema", func() bool {
		return messageWasNacked(emulator, id)
	})
	if emulator.Message(id).Acks != 0 {
		t.Fatal("acknowledged before persistence")
	}

	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, ctx, "subscriber failed to ACK after database recovery", func() bool {
		return emulator.Message(id).Acks > 0
	})

	snapshot, err := db.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 1 || snapshot.PullRequests[0].PRNumber != 101 ||
		snapshot.PullRequests[0].Repository != "org/repo" || snapshot.PullRequests[0].AuthorLogin != "author" {
		t.Fatalf("ACK without expected durable state: %+v", snapshot)
	}

	stop()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("subscriber failed to stop")
	}
}
