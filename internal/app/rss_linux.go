//go:build linux

package app

// rssKB converts getrusage ru_maxrss (KB on Linux) to KB.
func rssKB(v int64) int64 { return v }
