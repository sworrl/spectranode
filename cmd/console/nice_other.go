//go:build !linux

package main

func setThreadNice(int) {}
