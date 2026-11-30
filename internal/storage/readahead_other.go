//go:build !linux

package storage

import "os"

func readWhole(*os.File) {}
