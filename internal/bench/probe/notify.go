//go:build probe_ops && probe_notify && linux

package main

import "github.com/lixenwraith/config"

// With this tag the ops probe can have the system wake its watcher, and holds
// what that links; without it, it holds none of it
func init() { systemNotify = config.SystemNotify }
