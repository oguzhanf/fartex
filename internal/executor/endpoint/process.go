package endpoint

import (
	"context"
	"os"
	"strconv"

	c "github.com/oguzhanf/fartex/internal/containment"
)

// No native provider is installed. A qualified provider must establish
// the running image, service profile and protection classification from
// this handle and trusted inventory, failing on any unknown fact. Protection
// classification remains provisional. AgentPID must come from the registered
// local service independently of Workload. CreationTicks is the unsigned
// creation FILETIME from GetProcessTimes on this handle.
type windowsProcessAPI interface {
	AgentPID() (uint32, error)
	OpenProcess(access uint32, inherit bool, pid uint32) (uintptr, error)
	GetProcessId(uintptr) (uint32, error)
	CreationTicks(uintptr) (uint64, error)
	Workload(uintptr) (digest [32]byte, profile string, protected bool, err error)
	TerminateProcess(uintptr, uint32) error
	WaitForExit(context.Context, uintptr) error
	CloseHandle(uintptr) error
}

type windowsProcesses struct{ api windowsProcessAPI }
type windowsProcess struct {
	api      windowsProcessAPI
	handle   uintptr
	pid      uint32
	verified c.ProcessIdentity
	consumed bool
}

func allowedPID(api windowsProcessAPI, pid uint32) bool {
	agent, err := api.AgentPID()
	return err == nil && agent > 4 && pid > 4 && pid != uint32(os.Getpid()) && pid != agent
}

func (w windowsProcesses) OpenProcess(ctx context.Context, pid uint32) (ProcessHandle, error) {
	if ctx == nil || ctx.Err() != nil || guardMissing(w.api) || !allowedPID(w.api, pid) {
		return nil, errGuard
	}
	h, err := w.api.OpenProcess(processAccess, false, pid)
	if err != nil || h == 0 || h == ^uintptr(0) {
		return nil, errGuard
	}
	return &windowsProcess{api: w.api, handle: h, pid: pid}, nil
}

func (p *windowsProcess) Identity() (c.ProcessIdentity, bool, error) {
	p.verified = c.ProcessIdentity{}
	if p.consumed || p.handle == 0 {
		return c.ProcessIdentity{}, true, errGuard
	}
	id, protected, err := p.readIdentity()
	if err == nil && !protected {
		p.verified = id
	}
	return id, protected, err
}

func (p *windowsProcess) readIdentity() (c.ProcessIdentity, bool, error) {
	pid, err := p.api.GetProcessId(p.handle)
	if err != nil || pid != p.pid || !allowedPID(p.api, pid) {
		return c.ProcessIdentity{}, true, errGuard
	}
	ticks, err := p.api.CreationTicks(p.handle)
	if err != nil || ticks == 0 {
		return c.ProcessIdentity{}, true, errGuard
	}
	digest, profile, protected, err := p.api.Workload(p.handle)
	if err != nil || digest == [32]byte{} || profile == "" {
		return c.ProcessIdentity{}, true, errGuard
	}
	return c.ProcessIdentity{PID: pid, StartID: strconv.FormatUint(ticks, 10), WorkloadDigest: digest, RecoveryProfileID: profile}, protected, nil
}

func (p *windowsProcess) TerminateAndWait(ctx context.Context, expected c.ProcessIdentity) error {
	if p.consumed || p.handle == 0 || ctx == nil || ctx.Err() != nil || p.verified.PID == 0 || p.verified != expected {
		return errGuard
	}
	p.consumed = true
	current, protected, err := p.readIdentity()
	if err != nil || protected || current != expected || ctx.Err() != nil {
		return errGuard
	}
	if p.api.TerminateProcess(p.handle, 1) != nil {
		return errGuard
	}
	return p.api.WaitForExit(ctx, p.handle)
}

func (p *windowsProcess) Close() error {
	h := p.handle
	p.handle = 0
	p.consumed = true
	if h == 0 {
		return errGuard
	}
	return p.api.CloseHandle(h)
}
