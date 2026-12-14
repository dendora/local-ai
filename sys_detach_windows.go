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
// breakaway false is the fallback when the job refuses breakaway.
func detachedAttr(breakaway bool) *syscall.SysProcAttr {
	flags := uint32(detachedProcess | createNewProcessGroup)
	if breakaway {
		flags |= createBreakawayFromJob
	}
	return &syscall.SysProcAttr{CreationFlags: flags}
}
