//go:build windows

package endpoint

import "golang.org/x/sys/windows"

const processAccess = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_TERMINATE | windows.SYNCHRONIZE
