package claude_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"glitched/internal/api"
	"glitched/internal/provider"
	"glitched/internal/provider/claude"
)

// Windows keeps a run's processes in a job whose handle lives until a stop
// closes it. A Close that ran out of time has not stopped the run, and the
// Close that follows must.
func TestTheCloseAfterOneRanOutOfTimeEndsTheRunsJob(t *testing.T) {
	replay(t, "deaf", "")
	processes(t)
	thread := api.NewID()
	ad := &claude.Adapter{Path: must(os.Executable())}
	t.Cleanup(func() { ad.Close() })
	openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ag, err := ad.Open(openCtx, provider.SessionSpec{Thread: thread, Run: api.NewID(), Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if n := claude.Jobs(thread); n != 1 {
		t.Fatalf("the open run holds %d jobs, want 1", n)
	}
	closeCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	err = within(t, time.Second, "Close", func() error { return ag.Close(closeCtx) })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close returned %v, want its deadline", err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = ag.Close(closeCtx)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Close still fails after 10s: %v", err)
		}
	}
	if n := claude.Jobs(thread); n != 0 {
		t.Errorf("the closed run still holds %d jobs, want 0", n)
	}
}
