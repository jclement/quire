//go:build !windows

package memwatch

import (
	"os"
	"os/signal"
	"syscall"
)

// notifyRequests delivers SIGUSR1 to c until the returned func is called.
func notifyRequests(c chan<- os.Signal) (stop func()) {
	signal.Notify(c, syscall.SIGUSR1)
	return func() { signal.Stop(c) }
}
