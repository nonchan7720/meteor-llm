//go:build live && linux

package live

import "syscall"

// childProcAttr puts a server in a process group of its own, killed if the test binary dies
// without stopping it (a -timeout panic, for one).
func childProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
