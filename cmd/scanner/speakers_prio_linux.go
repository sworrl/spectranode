//go:build linux

package main

import "syscall"

// lowerSpkThread puts the speaker worker's (locked) OS thread at nice 19
// and the idle I/O class, like `nice -n 19 ionice -c3`: it only gets the
// CPU and disk nothing else wants. Linux applies both per thread.
func lowerSpkThread() {
	tid := syscall.Gettid()
	syscall.Setpriority(syscall.PRIO_PROCESS, tid, 19)
	syscall.Syscall(syscall.SYS_IOPRIO_SET, 1, uintptr(tid), 3<<13) // IOPRIO_WHO_PROCESS, IOPRIO_CLASS_IDLE
}
