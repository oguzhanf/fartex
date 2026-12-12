//go:build !linux

package chainsaw

func readRSS(pid int) (int64, bool) { return 0, false }
