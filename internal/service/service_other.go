//go:build !darwin && !linux && !windows

package service

import (
	"context"
	"errors"
)

var errUnsupported = errors.New("OS service management is not supported on this platform")

func Install(Spec) error             { return errUnsupported }
func Uninstall(bool) error           { return errUnsupported }
func Start(bool) error               { return errUnsupported }
func Stop(bool) error                { return errUnsupported }
func Restart(bool) error             { return errUnsupported }
func Status(bool) (StatusInfo, error) { return StatusInfo{Backend: "unsupported"}, nil }
func runIfWindowsService(_ func(context.Context) error) (bool, error) {
	return false, nil
}
