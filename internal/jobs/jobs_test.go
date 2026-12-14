package jobs

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
)

func TestEveryRunsImmediatelyRepeatsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runs := make(chan int, 10)
	n := 0
	done := make(chan struct{})
	go func() {
		Every(ctx, slog.New(slog.DiscardHandler), "test", time.Millisecond, func(context.Context) error {
			n++
			runs <- n
			if n == 1 {
				return errors.New("a failing run must not stop the job")
			}
			if n == 2 {
				panic("neither must a panic")
			}
			return nil
		})
		close(done)
	}()
	for want := 1; want <= 3; want++ {
		select {
		case got := <-runs:
			if got != want {
				t.Fatalf("run %d, want %d", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d never happened", want)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("job did not stop on cancel")
	}
}
