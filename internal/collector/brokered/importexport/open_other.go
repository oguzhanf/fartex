//go:build !linux && !darwin

package importexport

import "os"

func openStaged(root *os.Root, leaf string) (*os.File, error) {
	return root.Open(leaf)
}
