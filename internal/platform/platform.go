// Package platform handles desktop integration for Windows and Linux.
package platform

import (
	"os"
	"os/signal"
	"syscall"
)

func WaitForSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(ch)
	<-ch
}
