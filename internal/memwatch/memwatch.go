// Package memwatch catches a memory leak in the act. quire normally needs
// well under 200MB; when it grows far past that, what the owner needs is a
// profile of the process that grew, and by the time anyone looks it has
// usually been killed. So the process watches itself: past a threshold it
// writes heap and goroutine profiles to disk and logs one line saying so.
//
// Profiles hold function names, sizes and counts, never note text.
package memwatch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultThresholdMB is far above normal use and below a sensible
	// container limit, so a capture lands before the process is killed.
	DefaultThresholdMB = 500

	checkInterval = 10 * time.Second
	// growth is how much larger than the last capture memory must be to
	// earn another: a series shows what grows, one per check is noise.
	growth = 1.25
	// retryAfter spaces attempts when a capture fails, on a full disk say.
	retryAfter = 5 * time.Minute
	// keepCaptures bounds the disk used; the oldest go first.
	keepCaptures = 10

	stampFormat = "20060102-150405.000"
)

// Usage is one reading of the process's memory, in bytes.
type Usage struct {
	// Resident is memory the kernel must keep for this process: anonymous
	// pages only on Linux, since mapped files (index.db) can be dropped.
	Resident uint64
	// Heap is what Go's live and not-yet-collected objects occupy. Resident
	// far above Heap points outside the Go heap.
	Heap       uint64
	Goroutines int
}

// Watcher captures profiles into Dir.
type Watcher struct {
	Dir       string
	Threshold uint64
	// read is the memory reading, replaced by tests.
	read func() Usage
	next uint64
	// notBefore holds off the next attempt after a failed one.
	notBefore time.Time
}

// New returns a watcher that captures above thresholdMB; zero or less
// leaves only captures on request.
func New(dir string, thresholdMB int) *Watcher {
	threshold := uint64(max(thresholdMB, 0)) << 20
	return &Watcher{Dir: dir, Threshold: threshold, next: threshold, read: read}
}

// Run checks memory until ctx ends. SIGUSR1 captures at once, whatever the
// size, so a before and after can be compared around a suspect operation.
func (w *Watcher) Run(ctx context.Context) {
	request := make(chan os.Signal, 1)
	defer notifyRequests(request)()
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-request:
			_ = w.capture("requested", w.read())
		case <-ticker.C:
			w.check()
		}
	}
}

// check captures when memory has passed the next threshold.
func (w *Watcher) check() {
	if w.Threshold == 0 {
		return
	}
	usage := w.read()
	if usage.Resident < w.next {
		// A spike that passed must not leave the bar so high that a later
		// leak is never captured: doubling from here earns one again.
		w.next = min(w.next, max(w.Threshold, 2*usage.Resident))
		return
	}
	if time.Now().Before(w.notBefore) {
		return
	}
	if err := w.capture("threshold", usage); err != nil {
		w.notBefore = time.Now().Add(retryAfter)
		return
	}
	w.next = uint64(float64(usage.Resident) * growth)
}

func (w *Watcher) capture(reason string, usage Usage) error {
	stamp := time.Now().UTC().Format(stampFormat)
	attrs := []any{"reason", reason, "resident_mb", usage.Resident >> 20,
		"heap_mb", usage.Heap >> 20, "goroutines", usage.Goroutines}
	if err := w.write(stamp); err != nil {
		slog.Error("memory profile failed", append(attrs, "err", err)...)
		return err
	}
	slog.Warn("memory profile written", append(attrs, "dir", w.Dir, "stamp", stamp)...)
	return nil
}

// kinds are the profiles one capture holds, each in <stamp>.<kind>.pprof.
var kinds = []string{"heap", "goroutine"}

func (w *Watcher) path(stamp, kind string) string {
	return filepath.Join(w.Dir, stamp+"."+kind+".pprof")
}

// write saves both profiles under stamp, or neither. Old captures go first,
// so a full disk gets its space back before more is asked of it.
func (w *Watcher) write(stamp string) error {
	if err := os.MkdirAll(w.Dir, 0o700); err != nil {
		return fmt.Errorf("creating profile directory: %w", err)
	}
	if err := w.prune(keepCaptures - 1); err != nil {
		return err
	}
	// A heap profile describes the last collection, so collect first or it
	// misses whatever grew since.
	runtime.GC()
	for _, kind := range kinds {
		if err := writeProfile(w.path(stamp, kind), kind); err != nil {
			return errors.Join(err, w.remove(stamp))
		}
	}
	return nil
}

func writeProfile(path, name string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("creating %s profile: %w", name, err)
	}
	if err := pprof.Lookup(name).WriteTo(f, 0); err != nil {
		f.Close()
		return fmt.Errorf("writing %s profile: %w", name, err)
	}
	return f.Close()
}

// prune deletes all but the newest keep captures. It reads names rather than
// matching a pattern, which a data directory called "[a]" would change the
// meaning of, and leaves alone any file it did not name itself.
func (w *Watcher) prune(keep int) error {
	entries, err := os.ReadDir(w.Dir)
	if err != nil {
		return fmt.Errorf("pruning profiles: %w", err)
	}
	var stamps []string
	for _, entry := range entries {
		for _, kind := range kinds {
			stamp, ok := strings.CutSuffix(entry.Name(), "."+kind+".pprof")
			if _, err := time.Parse(stampFormat, stamp); ok && err == nil {
				stamps = append(stamps, stamp)
			}
		}
	}
	// Stamps sort by age.
	slices.Sort(stamps)
	stamps = slices.Compact(stamps)
	for len(stamps) > keep {
		if err := w.remove(stamps[0]); err != nil {
			return fmt.Errorf("pruning profiles: %w", err)
		}
		stamps = stamps[1:]
	}
	return nil
}

// remove deletes whatever exists of one capture.
func (w *Watcher) remove(stamp string) error {
	var errs []error
	for _, kind := range kinds {
		if err := os.Remove(w.path(stamp, kind)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func read() Usage {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	usage := Usage{Resident: m.Sys - m.HeapReleased, Heap: m.HeapAlloc, Goroutines: runtime.NumGoroutine()}
	if anon, ok := anonymousMemory("/proc/self/status"); ok {
		usage.Resident = anon
	}
	return usage
}

// anonymousMemory reads RssAnon from a Linux status file; false elsewhere,
// where Go's own accounting has to do.
func anonymousMemory(path string) (uint64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		value, found := strings.CutPrefix(lines.Text(), "RssAnon:")
		if !found {
			continue
		}
		kb, err := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(value, "kB")), 10, 64)
		return kb << 10, err == nil
	}
	return 0, false
}
