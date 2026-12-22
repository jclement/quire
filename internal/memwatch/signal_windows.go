package memwatch

import "os"

// notifyRequests does nothing: Windows has no SIGUSR1.
func notifyRequests(chan<- os.Signal) (stop func()) { return func() {} }
