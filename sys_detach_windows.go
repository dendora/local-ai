//go:build windows

package main

import "syscall"

const (
	createBreakawayFromJob = 0x01000000
	detachedProcess        = 0x00000008
	createNewProcessGroup  = 0x00000200
)

// detachedAttr starts the new server outside the scheduled task's job (which ends it with the old process) and
// without a console.
func detachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createBreakawayFromJob | detachedProcess | createNewProcessGroup}
}
