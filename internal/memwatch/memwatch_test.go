package memwatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func captures(t *testing.T, w *Watcher) int {
	t.Helper()
	entries, err := os.ReadDir(w.Dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".heap.pprof") {
			count++
		}
	}
	return count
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

func TestLeakAfterSpikeIsCaptured(t *testing.T) {
	w := New(t.TempDir(), 100)
	for _, step := range []struct {
		mb   uint64
		want int
	}{
		{4000, 1}, // a spike
		{150, 1},  // over
		{290, 1},  // less than double what it fell to
		{310, 2},  // a leak starting
	} {
		w.read = func() Usage { return Usage{Resident: step.mb << 20} }
		w.check()
		if got := captures(t, w); got != step.want {
			t.Fatalf("at %dMB: %d captures, want %d", step.mb, got, step.want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestFailedCaptureIsRetriedAndLeavesNothing(t *testing.T) {
	w := New(t.TempDir(), 100)
	w.read = func() Usage { return Usage{Resident: 100 << 20} }
	// A directory where the goroutine profile should go fails the second
	// file, after the first has been written.
	stamp := "20260101-000000.000"
	if err := os.Mkdir(w.path(stamp, "goroutine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.write(stamp); err == nil {
		t.Fatal("write succeeded")
	}
	if got := captures(t, w); got != 0 {
		t.Fatalf("a failed capture left %d heap profiles", got)
	}

	dir := w.Dir
	w.Dir = filepath.Join(dir, "file", "profiles")
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.check()
	w.Dir = dir
	w.check() // too soon
	if got := captures(t, w); got != 0 {
		t.Fatalf("%d captures straight after a failure, want none", got)
	}
	w.notBefore = time.Time{}
	w.check()
	if got := captures(t, w); got != 1 {
		t.Fatalf("%d captures once retried, want 1", got)
	}
}

func TestPruneTouchesOnlyItsOwnFiles(t *testing.T) {
	root := t.TempDir()
	w := New(filepath.Join(root, "[a]"), 0)
	sibling := New(filepath.Join(root, "a"), 0)
	mine := filepath.Join(w.Dir, "mine.pprof")
	for _, dir := range []string{w.Dir, sibling.Dir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(mine, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range keepCaptures + 3 {
		stamp := time.Unix(int64(i), 0).UTC().Format(stampFormat)
		if err := os.WriteFile(sibling.path(stamp, "heap"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.write(stamp); err != nil {
			t.Fatal(err)
		}
	}
	if got := captures(t, w); got != keepCaptures {
		t.Errorf("%d captures kept, want %d", got, keepCaptures)
	}
	if got := captures(t, sibling); got != keepCaptures+3 {
		t.Errorf("%d files left in the directory next door, want %d", got, keepCaptures+3)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("deleted a file it did not write: %v", err)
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
