//go:build fartextest && windows

package launcher

import "os"

func killSelf() { os.Exit(137) }
