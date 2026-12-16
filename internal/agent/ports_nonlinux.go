//go:build !linux

package agent

import (
	"github.com/bussolabs/closeyourit-agent/internal/entities/container"
	"github.com/bussolabs/closeyourit-agent/internal/entities/system"
)

// portManager does not exist outside Linux: the listening ports are read from /proc.
type portManager struct{}

// newPortManager returns nil for non-linux systems, so the ports block is omitted from the push.
func newPortManager() *portManager {
	return nil
}

// getStats returns nil for non-linux systems.
func (pm *portManager) getStats([]*container.Stats) []system.ListeningPort {
	return nil
}
