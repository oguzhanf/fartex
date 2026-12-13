package launcher

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	createJobObject          = kernel32.NewProc("CreateJobObjectW")
	assignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	terminateJobObject       = kernel32.NewProc("TerminateJobObject")
	thread32First            = kernel32.NewProc("Thread32First")
	thread32Next             = kernel32.NewProc("Thread32Next")
	openThread               = kernel32.NewProc("OpenThread")
	resumeThread             = kernel32.NewProc("ResumeThread")
)

type processTree uintptr

func startProcessTree(cmd *exec.Cmd) (processTree, error) {
	handle, _, callErr := createJobObject.Call(0, 0)
	if handle == 0 {
		return 0, fmt.Errorf("create the command's job object: %w", callErr)
	}
	tree := processTree(handle)
	// Assign the job before the executable can spawn a child. Go closes the
	// initial thread handle in Start, so retrieve the suspended thread by PID.
	const createSuspended = 0x00000004
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createSuspended}
	if err := cmd.Start(); err != nil {
		tree.close()
		return 0, err
	}
	var attachErr error
	err := cmd.Process.WithHandle(func(process uintptr) {
		if ok, _, callErr := assignProcessToJobObject.Call(handle, process); ok == 0 {
			attachErr = callErr
		}
	})
	if err == nil {
		err = attachErr
	}
	if err == nil {
		err = resumeInitialThread(uint32(cmd.Process.Pid))
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		tree.close()
		return 0, fmt.Errorf("start the command inside its job object: %w", err)
	}
	return tree, nil
}

type threadEntry struct {
	size, usage, id, ownerPID   uint32
	basePriority, deltaPriority int32
	flags                       uint32
}

func resumeInitialThread(pid uint32) error {
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(snapshot)
	var entry threadEntry
	entry.size = uint32(unsafe.Sizeof(entry))
	found, _, callErr := thread32First.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
	for found != 0 {
		if entry.size >= uint32(unsafe.Offsetof(entry.ownerPID)+unsafe.Sizeof(entry.ownerPID)) && entry.ownerPID == pid {
			const threadSuspendResume = 0x0002
			thread, _, callErr := openThread.Call(threadSuspendResume, 0, uintptr(entry.id))
			if thread == 0 {
				return callErr
			}
			defer syscall.CloseHandle(syscall.Handle(thread))
			count, _, callErr := resumeThread.Call(thread)
			if uint32(count) == ^uint32(0) {
				return callErr
			}
			return nil
		}
		entry.size = uint32(unsafe.Sizeof(entry))
		found, _, callErr = thread32Next.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
	}
	if errors.Is(callErr, syscall.ERROR_NO_MORE_FILES) {
		return errors.New("could not find the command's suspended thread")
	}
	return callErr
}

func (tree processTree) kill() error {
	if ok, _, callErr := terminateJobObject.Call(uintptr(tree), 1); ok == 0 {
		return callErr
	}
	return nil
}

func (tree processTree) close() {
	_ = syscall.CloseHandle(syscall.Handle(tree))
}
