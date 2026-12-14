//go:build !unix

package main

import "os"

func processRuns(pid int) bool {
	_, err := os.FindProcess(pid)
	return err == nil
}
