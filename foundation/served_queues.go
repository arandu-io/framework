package foundation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	fhttp "github.com/arandu-io/framework/http"
	"github.com/arandu-io/hesape/queue"
)

// WithServedQueues drains the named queues inside the process that serves.
//
// Without it the worker is `aru queue:work`, a second process from the same
// image, and a deployment that runs only the server drains nothing: every job
// waits, and the first sign is a customer who paid and was never told. A
// monolithic deployment -- one service, its database and its shared store --
// names here the queues the application uses, and serve runs one worker per
// queue beside the HTTP server, with the same handlers, the same options and
// the same batch report queue:work runs.
//
// The workers start with the other Background loops, in serve only: migrate,
// routes and every other command boot without them. They stop when the server
// shuts down, each finishing the job in hand. queue:work keeps working, so a
// deployment that later moves a queue to its own process removes the name
// here and starts the command there.
//
// The names are checked when Create runs: an empty name, a name given twice,
// or a served queue with no job handler registered stops the composition.
func (b *ApplicationBuilder) WithServedQueues(queues ...string) *ApplicationBuilder {
	b.servedQueues = append(b.servedQueues, queues...)
	return b
}

// checkServedQueues refuses a list serve could not honour.
func checkServedQueues(queues []string) error {
	seen := make(map[string]bool, len(queues))
	for _, q := range queues {
		name := strings.TrimSpace(q)
		if name == "" {
			return errors.New("arandu: WithServedQueues was given an empty queue name")
		}
		if name != q {
			return fmt.Errorf("arandu: WithServedQueues was given %q, with spaces around the queue name", q)
		}
		if seen[name] {
			return fmt.Errorf("arandu: WithServedQueues names the queue %q twice, which would drain it with two workers", name)
		}
		seen[name] = true
	}
	return nil
}

// daemon is what one served queue runs: a hesape worker, or a stand-in in a
// test.
type daemon interface {
	Daemon(ctx context.Context) (int, error)
}

// servedQueuesRestart is the pause before a worker that stopped is started
// again: long enough that a worker failing at once does not spin, short enough
// that a queue:restart is barely noticed.
const servedQueuesRestart = time.Second

// servedQueues runs one worker per named queue in the process that serves.
type servedQueues struct {
	queues []string
	// build makes the worker of one queue, the way queue:work makes its own.
	build func(queueName string) (daemon, error)
	log   *slog.Logger
	pause time.Duration

	mu     sync.Mutex
	cancel context.CancelFunc
	done   sync.WaitGroup
}

var (
	_ Module     = (*servedQueues)(nil)
	_ Background = (*servedQueues)(nil)
	_ Closable   = (*servedQueues)(nil)
)

// Name is the module identifier.
func (*servedQueues) Name() string { return "queue-workers" }

// Routes registers nothing: a worker is not reachable over HTTP.
func (*servedQueues) Routes(*fhttp.Router) {}

// Start builds every worker first, so a queue that cannot be drained stops the
// process before it serves, then runs each one until Close.
//
// A worker that stops on its own -- queue:restart, a memory or job limit, an
// error from the store -- is built again and started after a pause: in its own
// process the container would have restarted it, and here nothing else would.
func (s *servedQueues) Start(ctx context.Context) error {
	workers := make([]daemon, len(s.queues))
	for i, q := range s.queues {
		w, err := s.build(q)
		if err != nil {
			return fmt.Errorf("the worker of the %s queue: %w", q, err)
		}
		workers[i] = w
	}

	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()

	for i, q := range s.queues {
		s.done.Add(1)
		go s.drain(ctx, q, workers[i])
	}
	s.log.Info("queue workers started in the serving process", "queues", strings.Join(s.queues, ","))
	return nil
}

// drain runs the worker of one queue until the context ends.
func (s *servedQueues) drain(ctx context.Context, q string, w daemon) {
	defer s.done.Done()
	for {
		status, err := w.Daemon(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.log.Error("queue worker stopped, starting it again", "queue", q, "error", err)
		} else {
			s.log.Info("queue worker stopped, starting it again", "queue", q, "status", status)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.pause):
		}
		next, err := s.build(q)
		if err != nil {
			s.log.Error("queue worker could not be built again, keeping the previous one", "queue", q, "error", err)
			continue
		}
		w = next
	}
}

// Close stops every worker and waits, until ctx ends, for the jobs in hand.
func (s *servedQueues) Close(ctx context.Context) error {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()

	finished := make(chan struct{})
	go func() {
		s.done.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("queue workers still running at shutdown: %w", ctx.Err())
	}
}

// servedQueuesModule makes the module over the worker queue:work would make,
// one per queue.
func servedQueuesModule(a *Application, d *Drivers, jobs func(*queue.Worker), queues []string) *servedQueues {
	deps := queueDeps(a, d, jobs).Worker
	return &servedQueues{
		queues: queues,
		log:    a.log,
		pause:  servedQueuesRestart,
		build: func(name string) (daemon, error) {
			options := deps.Options
			options.Queue = name
			if deps.Recorder != nil {
				options.Recorder = deps.Recorder()
			}
			w := queue.NewWorker(deps.Queue, options)
			if deps.Register != nil {
				deps.Register(w)
			}
			if len(w.Names()) == 0 {
				return nil, errors.New("no job handlers are registered, and a worker that knows no job by name would take each one off the queue only to fail it")
			}
			w.FlushState()
			return w, nil
		},
	}
}
