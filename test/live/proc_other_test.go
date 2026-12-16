//go:build live && unix && !linux

package live

import "syscall"

// childProcAttr puts a server in a process group of its own.
func childProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
