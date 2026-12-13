//go:build !windows

package main

func diskAvailableBytes(string) (uint64, error) {
	return ^uint64(0), nil
}
