//go:build !linux && !freebsd

package metrics

func fileCache() uint64 { return 0 }

func isCard(string) bool { return false }
