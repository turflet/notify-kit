package worker

import (
	"context"
	"time"

	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Poll runs fn every interval until ctx is cancelled. When fn reports it
// did work (n > 0) it runs again immediately to drain backlogs; errors are
// logged and retried on the next tick.
func Poll(ctx context.Context, name string, interval time.Duration, fn func(context.Context) (int, error)) {
	lg := notiflog.L().With("component", name)
	lg.Info("poller.started", "interval", interval.String())
	defer lg.Info("poller.stopped")

	for {
		n, err := fn(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			lg.Error("poller.run_failed", notiflog.Err(err))
		}
		if n > 0 && err == nil {
			continue
		}
		if !wait(ctx, interval) {
			return
		}
	}
}
