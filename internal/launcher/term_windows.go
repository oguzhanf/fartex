//go:build windows

package launcher

import (
	"errors"
	"os"
	"unsafe"
)

// disableEcho turns the echo of the console off and returns the function that puts
// the saved mode back.
func disableEcho() (func(), error) {
	const enableEchoInput = 0x0004
	handle := os.Stdin.Fd()
	var mode uint32
	if ok, _, _ := kernel32.NewProc("GetConsoleMode").Call(handle, uintptr(unsafe.Pointer(&mode))); ok == 0 {
		return nil, errors.New("the console mode could not be read")
	}
	if ok, _, _ := kernel32.NewProc("SetConsoleMode").Call(handle, uintptr(mode&^enableEchoInput)); ok == 0 {
		return nil, errors.New("the echo of the console could not be turned off")
	}
	return func() {
		kernel32.NewProc("SetConsoleMode").Call(handle, uintptr(mode))
	}, nil
}
