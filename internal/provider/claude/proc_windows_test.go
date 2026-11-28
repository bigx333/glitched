package claude

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"glitched/internal/api"

	"golang.org/x/sys/windows"
)

// Two stops of one launch at once, one by its mark and one by its
// thread's, must not both close its job's handle, nor read a handle the
// other closed as a job still running, and neither may say the launch is
// over before it is.
func TestTwoStopsOfALaunchAtOnceBothEndIt(t *testing.T) {
	for range 20 {
		thread := api.NewID()
		m := launchMark(thread, api.NewID())
		marks := []mark{m, threadMark(thread)}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := Command(context.Background(), self)
		cmd.Env = append(cmd.Env, "GLITCHED_FAKE_SLEEP=60s")
		contain(cmd, m)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := confine(cmd, m); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopRun(context.Background(), m); cmd.Process.Kill() })
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		found := make([]bool, 2)
		early := make([]bool, 2)
		for i := range errs {
			wg.Go(func() {
				found[i], errs[i] = stopRun(context.Background(), marks[i])
				ev, _ := windows.WaitForSingleObject(h, 0)
				early[i] = errs[i] == nil && ev != windows.WAIT_OBJECT_0
			})
		}
		wg.Wait()
		windows.CloseHandle(h)
		for i, err := range errs {
			if err != nil || early[i] {
				t.Fatalf("stopRun = %v, %v, with the process still running: %v", found[i], err, early[i])
			}
		}
		if !found[0] && !found[1] {
			t.Fatal("neither stop found the run's process")
		}
		cmd.Wait()
	}
}

// Once a stop has listed a job's processes, no process can join the job
// while one is in it, and the ones already in it run on until the job is
// killed.
func TestAListedJobTakesNoNewProcess(t *testing.T) {
	m := launchMark(api.NewID(), api.NewID())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command(context.Background(), self)
	cmd.Env = append(cmd.Env, "GLITCHED_FAKE_SLEEP=60s")
	contain(cmd, m)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := confine(cmd, m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopRun(context.Background(), m); cmd.Process.Kill(); cmd.Wait() })
	in, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(in) })
	jobs.Lock()
	held := jobs.of[m]
	jobs.Unlock()
	if len(held) != 1 {
		t.Fatalf("%d jobs for the launch, want 1", len(held))
	}
	job := held[0]
	members := processes([]windows.Handle{job})
	for _, p := range members {
		windows.CloseHandle(p)
	}
	if len(members) != 1 {
		t.Fatalf("processes listed %d, want 1", len(members))
	}

	late := Command(context.Background(), self)
	late.Env = append(late.Env, "GLITCHED_FAKE_SLEEP=60s")
	if err := late.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { late.Process.Kill(); late.Wait() })
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(late.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	err = windows.AssignProcessToJobObject(job, h)
	if !errors.Is(err, windows.ERROR_NOT_ENOUGH_QUOTA) {
		t.Fatalf("a process joined a listed job: AssignProcessToJobObject = %v, want %v", err, windows.ERROR_NOT_ENOUGH_QUOTA)
	}
	if ev, _ := windows.WaitForSingleObject(in, 0); ev == windows.WAIT_OBJECT_0 {
		t.Fatal("the process already in the job ended when it was listed")
	}
}

// A job a stop has listed still ends its processes when its last handle
// closes.
func TestAListedJobStillEndsItsProcessesWhenClosed(t *testing.T) {
	m := launchMark(api.NewID(), api.NewID())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command(context.Background(), self)
	cmd.Env = append(cmd.Env, "GLITCHED_FAKE_SLEEP=60s")
	contain(cmd, m)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := confine(cmd, m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	in, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(in) })
	jobs.Lock()
	held := jobs.of[m]
	delete(jobs.of, m)
	jobs.Unlock()
	if len(held) != 1 {
		t.Fatalf("%d jobs for the launch, want 1", len(held))
	}
	for _, p := range processes(held) {
		windows.CloseHandle(p)
	}
	windows.CloseHandle(held[0])
	if ev, _ := windows.WaitForSingleObject(in, 2000); ev != windows.WAIT_OBJECT_0 {
		t.Fatal("the job's process still runs 2s after its job closed")
	}
}
