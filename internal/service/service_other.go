//go:build !windows && !linux && !darwin

package service

import "errors"

var errUnsupported = errors.New("start on login is not supported on this system")

func Enable(exe, home string) (Result, error) { return Result{}, errUnsupported }
func Disable() (Result, error)                { return Result{}, errUnsupported }
func Enabled() bool                           { return false }
