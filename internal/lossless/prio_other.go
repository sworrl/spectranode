//go:build !linux

package lossless

func lowerThread()                                   {}
func lowerPID(int)                                   {}
func diskFree(string) (avail, total uint64, ok bool) { return 0, 0, false }
