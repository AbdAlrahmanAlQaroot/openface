//go:build !unix && !windows

package main

import "fmt"

func diskFreeBytes(_ string) (uint64, error) {
	return 0, fmt.Errorf("disk free space check unsupported on this platform")
}
