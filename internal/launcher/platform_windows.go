//go:build windows

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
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
	return protectPath(file.Name(), "")
}

func protectStateHome(path string) error {
	return protectPath(path, "OICI")
}

// Windows has no directory fsync. MoveFileEx is called with WRITE_THROUGH.
func syncStateDir(string) error { return nil }

func moveStateFile(from, to string) error {
	source, err := syscall.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	target, err := syscall.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	const replaceAndFlush = 0x00000009
	ok, _, callErr := kernel32.NewProc("MoveFileExW").Call(
		uintptr(unsafe.Pointer(source)), uintptr(unsafe.Pointer(target)), replaceAndFlush)
	if ok == 0 {
		return callErr
	}
	return nil
}

func currentUserSID() (string, error) {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String()
}

func protectPath(name, inheritance string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	return setPathDACL(name, "D:P(A;"+inheritance+";FA;;;"+sid+")")
}

func setPathDACL(name, rules string) error {
	descriptor, err := stateSecurityDescriptor(rules)
	if err != nil {
		return err
	}
	defer kernel32.NewProc("LocalFree").Call(descriptor)
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	ok, _, callErr := advapi32.NewProc("SetFileSecurityW").Call(
		uintptr(unsafe.Pointer(path)), daclSecurityInformation|protectedDaclSecurityInformation, descriptor)
	if ok == 0 {
		return callErr
	}
	return nil
}

const (
	daclSecurityInformation          = 0x00000004
	protectedDaclSecurityInformation = 0x80000000
)

func stateSecurityDescriptor(rules string) (uintptr, error) {
	sddl, err := syscall.UTF16PtrFromString(rules)
	if err != nil {
		return 0, err
	}
	var descriptor uintptr
	ok, _, callErr := advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW").Call(
		uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&descriptor)), 0)
	if ok == 0 {
		return 0, callErr
	}
	return descriptor, nil
}

func openStateHomeForRepair(name string) (*os.File, error) {
	const writeDACL = 0x00040000
	return openStateHandle(name, syscall.GENERIC_READ|writeDACL)
}

func openStateCreationRecord(name string) (*os.File, error) {
	return openStateHandle(name, syscall.GENERIC_READ)
}

func openStateHandle(name string, access uint32) (*os.File, error) {
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	const openReparsePoint = 0x00200000
	handle, err := syscall.CreateFile(path, access,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS|openReparsePoint, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}

func stateFileIdentity(file *os.File) (string, error) {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func repairStateHome(dir *os.File) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	descriptor, err := stateSecurityDescriptor("D:P(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	defer kernel32.NewProc("LocalFree").Call(descriptor)
	var present, defaulted uint32
	var dacl uintptr
	ok, _, callErr := advapi32.NewProc("GetSecurityDescriptorDacl").Call(descriptor,
		uintptr(unsafe.Pointer(&present)), uintptr(unsafe.Pointer(&dacl)), uintptr(unsafe.Pointer(&defaulted)))
	if ok == 0 {
		return callErr
	}
	status, _, _ := advapi32.NewProc("SetSecurityInfo").Call(dir.Fd(), 1,
		daclSecurityInformation|protectedDaclSecurityInformation, 0, 0, dacl, 0)
	if status != 0 {
		return syscall.Errno(status)
	}
	return nil
}

func checkStateOwner(name string, _ os.FileInfo, private bool) error {
	return checkStateACL(name, nil, private)
}

func checkStateFileOwner(file *os.File, _ os.FileInfo) error {
	return checkStateACL(file.Name(), file, true)
}

func checkStateACL(name string, file *os.File, private bool) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	var owner *syscall.SID
	var dacl, descriptor *byte
	var status uintptr
	if file == nil {
		name16, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		status, _, _ = advapi32.NewProc("GetNamedSecurityInfoW").Call(
			uintptr(unsafe.Pointer(name16)), 1, 5, uintptr(unsafe.Pointer(&owner)), 0,
			uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&descriptor)))
	} else {
		status, _, _ = advapi32.NewProc("GetSecurityInfo").Call(
			file.Fd(), 1, 5, uintptr(unsafe.Pointer(&owner)), 0,
			uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&descriptor)))
	}
	if status != 0 {
		return syscall.Errno(status)
	}
	defer kernel32.NewProc("LocalFree").Call(uintptr(unsafe.Pointer(descriptor)))
	if owner == nil {
		return errors.New("the state folder has no owner")
	}
	ownerSID, err := owner.String()
	if err != nil || ownerSID != sid {
		return errors.New("the state folder is not owned by the current user")
	}
	if dacl == nil {
		return &stateAccessError{problem: "Everyone has write access to the state folder because it has no access restrictions.", fix: stateACLFix(name, sid, nil)}
	}
	var aclInfo [3]uint32
	ok, _, callErr := advapi32.NewProc("GetAclInformation").Call(
		uintptr(unsafe.Pointer(dacl)), uintptr(unsafe.Pointer(&aclInfo[0])), 12, 2)
	if ok == 0 {
		return callErr
	}
	grants := map[string]string{}
	var order, explicit []string
	for i := uint32(0); i < aclInfo[0]; i++ {
		var ace *byte
		ok, _, callErr = advapi32.NewProc("GetAce").Call(uintptr(unsafe.Pointer(dacl)), uintptr(i), uintptr(unsafe.Pointer(&ace)))
		if ok == 0 {
			return callErr
		}
		switch *ace {
		case 1: // ACCESS_DENIED_ACE_TYPE
			continue
		case 0: // ACCESS_ALLOWED_ACE_TYPE
		default:
			return errors.New("the state folder has an unsupported access control entry")
		}
		principal := (*syscall.SID)(unsafe.Add(unsafe.Pointer(ace), 8))
		aceSID, err := principal.String()
		if err != nil {
			return err
		}
		if aceSID == sid || !private && (aceSID == "S-1-5-18" || aceSID == "S-1-5-32-544") {
			continue
		}
		mask := *(*uint32)(unsafe.Add(unsafe.Pointer(ace), 4))
		const writeAccess = 0x500D0156 // Generic write/all, delete, write DACL/owner and file/directory write rights.
		if private || mask&writeAccess != 0 {
			principalName := aceSID
			if account, domain, _, err := principal.LookupAccount(""); err == nil {
				principalName = account + " (" + aceSID + ")"
				if domain != "" {
					principalName = domain + `\` + principalName
				}
			}
			if grants[aceSID] == "" {
				order = append(order, aceSID)
				grants[aceSID] = principalName + " has access"
			}
			if mask&writeAccess != 0 {
				grants[aceSID] = principalName + " has write access"
			}
			const inheritedACE = 0x10
			if *(*byte)(unsafe.Add(unsafe.Pointer(ace), 1))&inheritedACE == 0 && !slices.Contains(explicit, aceSID) {
				explicit = append(explicit, aceSID)
			}
		}
	}
	if len(order) != 0 {
		var details []string
		for _, id := range order {
			details = append(details, grants[id])
		}
		return &stateAccessError{problem: "The state folder or its contents grant access beyond the owner. " + strings.Join(details, "; ") + ".",
			fix: stateACLFix(name, sid, explicit)}
	}
	return nil
}

func stateACLFix(path, owner string, explicit []string) string {
	path = "'" + strings.ReplaceAll(path, "'", "''") + "'"
	base := "icacls.exe " + path
	fix := "Run in PowerShell: " + base + " /inheritance:r /grant:r '*" + owner + ":(OI)(CI)F'"
	if len(explicit) != 0 {
		fix += "\n" + base + " /remove:g '*" + strings.Join(explicit, "' '*") + "'"
	}
	return fix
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

func protectReachApprovalKey(file *os.File) error {
	return protectSecret(file)
}

func reachApprovalGroup(_ bool) int { return 0 }
