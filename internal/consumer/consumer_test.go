package consumer

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/events"
)

type applierFunc func(ctx context.Context, ev *events.Event) (bool, error)

func (f applierFunc) Apply(ctx context.Context, ev *events.Event) (bool, error) {
	return f(ctx, ev)
}

func TestPersistFinishesBeforeAckDuringShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	committed, acked, nacked := false, false, false
	applied, err := persist(ctx, &events.Event{}, applierFunc(func(writeCtx context.Context, _ *events.Event) (bool, error) {
		// Simulate SIGTERM while the database transaction is in progress.
		cancel()
		if err := writeCtx.Err(); err != nil {
			t.Fatalf("shutdown canceled in-flight transaction: %v", err)
		}
		deadline, ok := writeCtx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second {
			t.Fatal("database write must have a bounded deadline")
		}
		if acked {
			t.Fatal("acknowledged before commit")
		}
		committed = true
		return true, nil
	}), func() {
		if !committed {
			t.Fatal("acknowledged before commit")
		}
		acked = true
	}, func() { nacked = true })
	if err != nil || !applied || !committed || !acked || nacked {
		t.Fatalf("unexpected result: applied=%v err=%v committed=%v acked=%v nacked=%v", applied, err, committed, acked, nacked)
	}
}

func TestPersistFailureNacks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	commitErr := errors.New("commit failed")
	acked, nacked := false, false
	applied, err := persist(ctx, &events.Event{}, applierFunc(func(writeCtx context.Context, _ *events.Event) (bool, error) {
		if err := writeCtx.Err(); err != nil {
			t.Fatalf("accepted delivery inherited shutdown cancellation: %v", err)
		}
		return false, commitErr
	}), func() { acked = true }, func() { nacked = true })
	if !errors.Is(err, commitErr) || applied || acked || !nacked {
		t.Fatalf("failed persistence: applied=%v err=%v acked=%v nacked=%v", applied, err, acked, nacked)
	}
}

func TestRunValidation(t *testing.T) {
	noop := applierFunc(func(context.Context, *events.Event) (bool, error) { return true, nil })
	if err := Run(context.Background(), "", "sub", noop, slog.Default()); err == nil {
		t.Fatal("expected error for missing project")
	}
	if err := Run(context.Background(), "proj", "", noop, slog.Default()); err == nil {
		t.Fatal("expected error for missing subscription")
	}
	if err := Run(context.Background(), "proj", "sub", nil, slog.Default()); err == nil {
		t.Fatal("expected error for nil applier")
	}
}
