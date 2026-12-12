//go:build windows

package launcher

import (
	"context"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
)

func diskFree(path string) (uint64, error) {
	directory, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var free uint64
	ok, _, callErr := kernel32.NewProc("GetDiskFreeSpaceExW").Call(
		uintptr(unsafe.Pointer(directory)), uintptr(unsafe.Pointer(&free)), 0, 0)
	if ok == 0 {
		return 0, callErr
	}
	return free, nil
}

func protectSecret(file *os.File) error {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	sid, err := user.User.Sid.String()
	if err != nil {
		return err
	}
	sddl, err := syscall.UTF16PtrFromString("D:P(A;;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	var descriptor uintptr
	ok, _, callErr := advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW").Call(
		uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&descriptor)), 0)
	if ok == 0 {
		return callErr
	}
	defer kernel32.NewProc("LocalFree").Call(descriptor)

	path, err := syscall.UTF16PtrFromString(file.Name())
	if err != nil {
		return err
	}
	const daclSecurityInformation = 0x00000004
	const protectedDaclSecurityInformation = 0x80000000
	ok, _, callErr = advapi32.NewProc("SetFileSecurityW").Call(
		uintptr(unsafe.Pointer(path)), daclSecurityInformation|protectedDaclSecurityInformation, descriptor)
	if ok == 0 {
		return callErr
	}
	return nil
}

func lockFile(file *os.File) error {
	const exclusiveImmediately = 0x00000003
	var overlapped syscall.Overlapped
	ok, _, callErr := kernel32.NewProc("LockFileEx").Call(
		file.Fd(), exclusiveImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if ok == 0 {
		return callErr
	}
	return nil
}

func openBrowser(ctx context.Context, runner Runner, url string) bool {
	return runCommand(ctx, runner, "rundll32.exe", "url.dll,FileProtocolHandler", url).ok()
}

// shareSecret is protectSecret on Windows: the file is readable only by the user
// of the launcher. Docker Desktop reads the file as that user and gives it to the
// container, so no other right is needed.
func shareSecret(file *os.File) error {
	return protectSecret(file)
}
