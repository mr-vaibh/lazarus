//go:build darwin

package app

// rssKB converts getrusage ru_maxrss (bytes on macOS) to KB.
func rssKB(v int64) int64 { return v / 1024 }
