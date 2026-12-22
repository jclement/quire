package memwatch

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func captures(t *testing.T, w *Watcher) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(w.Dir, "*.heap.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func TestCheckCapturesAsMemoryGrows(t *testing.T) {
	w := New(filepath.Join(t.TempDir(), "profiles"), 100)
	for _, step := range []struct {
		mb   uint64
		want int
	}{
		{99, 0},  // below the threshold
		{100, 1}, // at it
		{110, 1}, // not enough growth for another
		{126, 2}, // a quarter more than the last capture
		{50, 2},
	} {
		w.read = func() Usage { return Usage{Resident: step.mb << 20} }
		w.check()
		if got := captures(t, w); got != step.want {
			t.Fatalf("at %dMB: %d captures, want %d", step.mb, got, step.want)
		}
		time.Sleep(2 * time.Millisecond) // stamps are per millisecond
	}
}

func TestZeroThresholdNeverCaptures(t *testing.T) {
	w := New(t.TempDir(), 0)
	w.read = func() Usage { return Usage{Resident: 1 << 40} }
	w.check()
	if got := captures(t, w); got != 0 {
		t.Fatalf("%d captures, want none", got)
	}
}

func TestSignalCaptures(t *testing.T) {
	// Held by the test too, so a signal sent before Run is listening is
	// ignored rather than killing the test binary.
	w := New(t.TempDir(), 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGUSR1)
	defer signal.Stop(guard)
	go func() { defer close(done); w.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for captures(t, w) == 0 && time.Now().Before(deadline) {
		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if captures(t, w) == 0 {
		t.Fatal("SIGUSR1 wrote no profile")
	}
}

func TestPruneKeepsNewest(t *testing.T) {
	w := New(t.TempDir(), 0)
	for i := range keepCaptures + 3 {
		if err := w.write(time.Unix(int64(i), 0).UTC().Format(stampFormat)); err != nil {
			t.Fatal(err)
		}
	}
	if got := captures(t, w); got != keepCaptures {
		t.Fatalf("%d captures kept, want %d", got, keepCaptures)
	}
	oldest := time.Unix(0, 0).UTC().Format(stampFormat)
	if _, err := os.Stat(filepath.Join(w.Dir, oldest+".heap.pprof")); !os.IsNotExist(err) {
		t.Fatalf("oldest capture still there (err %v)", err)
	}
}

func TestAnonymousMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(path, []byte("Name:\tquire\nVmRSS:\t  9000 kB\nRssAnon:\t    8596 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := anonymousMemory(path); !ok || got != 8596<<10 {
		t.Fatalf("got %d, %v", got, ok)
	}
	if _, ok := anonymousMemory(filepath.Join(t.TempDir(), "missing")); ok {
		t.Fatal("a missing file reported a reading")
	}
}
