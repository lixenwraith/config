//go:build !(linux || darwin || dragonfly || freebsd || netbsd || openbsd)

package config

import "errors"

// reports are none on a host config asks for no report of a change: there
// SystemNotify fails, and a watcher polls
type reports struct{}

func openReports(string) (*reports, error) { return nil, errors.ErrUnsupported }
func (*reports) add(string, bool) error    { return errors.ErrUnsupported }
func (*reports) wait() bool                { return false }
func (*reports) stop()                     {}
