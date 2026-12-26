//go:build !linux && !darwin

package main

func fdTermWidth(_ uintptr) int {
	return 0
}
