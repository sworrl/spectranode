//go:build linux

package main

import "syscall"

func setThreadNice(n int) { syscall.Setpriority(syscall.PRIO_PROCESS, syscall.Gettid(), n) }
