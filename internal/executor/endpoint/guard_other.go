//go:build !windows

package endpoint

// Mirror the fixed Windows mask for the portable synthetic API.
const processAccess = 0x1000 | 0x0001 | 0x100000
