//go:build !windows

package memwatch

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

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
