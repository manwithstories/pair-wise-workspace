package main

import (
	"time"
)

func newTimer(ns int64) <-chan time.Time {
	return time.After(time.Duration(ns))
}
