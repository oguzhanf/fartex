package broker

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	storeKernel  = syscall.NewLazyDLL("kernel32.dll")
	storeLock    = storeKernel.NewProc("LockFileEx")
	storeReplace = storeKernel.NewProc("MoveFileExW")
)

func lockStore(path string) (func(), error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	const exclusive = 2
	var position syscall.Overlapped
	result, _, callErr := storeLock.Call(lock.Fd(), exclusive, 0, 1, 0, uintptr(unsafe.Pointer(&position)))
	if result == 0 {
		_ = lock.Close()
		return nil, callErr
	}
	return func() { _ = lock.Close() }, nil
}

func replaceAndSync(temp, path string) error {
	source, err := syscall.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	destination, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	// Windows has no directory fsync through os.File. Request a write-through
	// move after syncing the staging file, with replacement on the same volume.
	const replaceExisting = 1
	const writeThrough = 8
	result, _, callErr := storeReplace.Call(uintptr(unsafe.Pointer(source)), uintptr(unsafe.Pointer(destination)), replaceExisting|writeThrough)
	if result == 0 {
		return callErr
	}
	return nil
}
