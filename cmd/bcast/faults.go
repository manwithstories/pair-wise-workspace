package main

import "bcast/internal/fault"

func faultKindName(err error) string {
	return fault.KindOf(err).String()
}
