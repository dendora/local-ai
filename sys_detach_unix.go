//go:build !windows

package main

import "syscall"

// detachedAttr starts the new server in its own session, so it outlives this process.
func detachedAttr(bool) *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
