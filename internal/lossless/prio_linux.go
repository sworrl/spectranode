//go:build linux

package lossless

import "syscall"

// Background priority: nice 19 and the idle I/O class (ionice -c3), the
// same as `nice -n 19 ionice -c3`. Linux applies both per thread, so
// lowering the calling (locked) OS thread leaves the rest of the service
// at normal priority; children forked from it inherit the setting.

const (
	ioprioWhoProcess = 1
	ioprioClassIdle  = 3
	ioprioClassShift = 13
)

func lowerThread() {
	tid := syscall.Gettid()
	syscall.Setpriority(syscall.PRIO_PROCESS, tid, 19)
	syscall.Syscall(syscall.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(tid), ioprioClassIdle<<ioprioClassShift)
}

func lowerPID(pid int) {
	syscall.Setpriority(syscall.PRIO_PROCESS, pid, 19)
	syscall.Syscall(syscall.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(pid), ioprioClassIdle<<ioprioClassShift)
}

func diskFree(path string) (avail, total uint64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, 0, false
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), true
}
