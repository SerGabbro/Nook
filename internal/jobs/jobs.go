package jobs

import (
	"context"
	"log/slog"
	"time"
)

// Every runs fn immediately and then once per interval until ctx is
// cancelled. Runs never overlap. It blocks, so call it in a goroutine.
func Every(ctx context.Context, log *slog.Logger, name string, interval time.Duration, fn func(context.Context) error) {
	run := func() {
		defer func() {
			if v := recover(); v != nil {
				log.Error("job panicked", "job", name, "panic", v)
			}
		}()
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			log.Error("job failed", "job", name, "err", err)
		}
	}
	run()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}
