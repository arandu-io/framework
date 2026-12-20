package feature

import (
	"context"
	"strings"
	"testing"

	"github.com/arandu-io/framework/foundation"
	"github.com/arandu-io/hesape/auth"
	"github.com/arandu-io/hesape/queue"
	"github.com/arandu-io/hesape/queue/jobs"
)

// TestServedQueuesNeedAJobToDrainAndAProperName: a monolithic deployment names
// its queues and serve drains them; the composition refuses a served queue
// with no handler to run and a name given twice, and accepts the list when the
// application registers its jobs -- queue:work stays answered beside it.
func TestServedQueuesNeedAJobToDrainAndAProperName(t *testing.T) {
	_, err := configured(t, func(b *foundation.ApplicationBuilder) {
		b.WithServedQueues("default", "webhooks")
	})
	if err == nil || !strings.Contains(err.Error(), "no job handler") {
		t.Fatalf("Create with served queues and no job answered %v, want the missing handler named", err)
	}

	jobsOf := func(w *queue.Worker) error {
		w.HandleFunc("invoice.send", func(context.Context, auth.Grant, *jobs.Job) error { return nil })
		return nil
	}
	_, err = configured(t, func(b *foundation.ApplicationBuilder) {
		b.WithJobs(jobsOf).WithServedQueues("webhooks", "webhooks")
	})
	if err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("Create with a queue named twice answered %v, want it refused", err)
	}

	app := mustConfigure(t, func(b *foundation.ApplicationBuilder) {
		b.WithJobs(jobsOf).WithServedQueues("default", "webhooks")
	})
	stdout, _, status := run(t, app, "help")
	if status != 0 || !strings.Contains(stdout, "  queue:work ") {
		t.Errorf("with served queues the listing exited %d and lacks queue:work:\n%s", status, stdout)
	}
}
