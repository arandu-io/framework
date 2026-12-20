package foundation

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stubDaemon stands in for a hesape worker: it counts its runs, returns at once
// for the first `quits` runs, as a worker told to restart does, and otherwise
// blocks until the context ends.
type stubDaemon struct {
	runs  *atomic.Int32
	quits int32
}

func (s stubDaemon) Daemon(ctx context.Context) (int, error) {
	if s.runs.Add(1) <= s.quits {
		return 0, nil
	}
	<-ctx.Done()
	return 0, nil
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestServeDrainsEveryNamedQueueAndStartsAStoppedWorkerAgain: one worker per
// queue, each started in serve; a worker that stops on its own is built and
// started again, as a container would restart a queue:work process; Close
// stops them all and waits.
func TestServeDrainsEveryNamedQueueAndStartsAStoppedWorkerAgain(t *testing.T) {
	var mu sync.Mutex
	built := map[string]int{}
	runs := map[string]*atomic.Int32{"default": {}, "webhooks": {}}
	s := &servedQueues{
		queues: []string{"default", "webhooks"},
		log:    quietLogger(),
		pause:  time.Millisecond,
		build: func(q string) (daemon, error) {
			mu.Lock()
			built[q]++
			mu.Unlock()
			quits := int32(0)
			if q == "webhooks" {
				quits = 2
			}
			return stubDaemon{runs: runs[q], quits: quits}, nil
		},
	}

	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runs["webhooks"].Load() < 3 || runs["default"].Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("after 2s the webhooks worker ran %d times and the default %d, want 3 and 1", runs["webhooks"].Load(), runs["default"].Load())
		}
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if built["default"] != 1 || built["webhooks"] != 3 {
		t.Errorf("workers built %v, want default once and webhooks three times (two restarts)", built)
	}
}

// TestAQueueThatCannotBeDrainedStopsServeBeforeItServes: every worker is built
// before any starts, so a queue with no handler refuses Start and nothing runs.
func TestAQueueThatCannotBeDrainedStopsServeBeforeItServes(t *testing.T) {
	var started atomic.Int32
	s := &servedQueues{
		queues: []string{"default", "webhooks"},
		log:    quietLogger(),
		pause:  time.Millisecond,
		build: func(q string) (daemon, error) {
			if q == "webhooks" {
				return nil, errors.New("no job handlers are registered")
			}
			return stubDaemon{runs: &started}, nil
		},
	}
	err := s.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "webhooks") {
		t.Fatalf("Start answered %v, want the webhooks queue named", err)
	}
	time.Sleep(10 * time.Millisecond)
	if started.Load() != 0 {
		t.Errorf("a worker ran although Start refused")
	}
	if err := s.Close(context.Background()); err != nil {
		t.Errorf("Close after a refused Start: %v", err)
	}
}

// TestTheServedQueuesAreCheckedWhenTheApplicationIsComposed: an empty name, a
// name with spaces and a name given twice are refused; distinct names pass.
func TestTheServedQueuesAreCheckedWhenTheApplicationIsComposed(t *testing.T) {
	for _, bad := range [][]string{{""}, {" webhooks"}, {"default", "default"}} {
		if checkServedQueues(bad) == nil {
			t.Errorf("checkServedQueues(%q) passed", bad)
		}
	}
	if err := checkServedQueues([]string{"default", "webhooks"}); err != nil {
		t.Errorf("checkServedQueues(default, webhooks): %v", err)
	}
}
