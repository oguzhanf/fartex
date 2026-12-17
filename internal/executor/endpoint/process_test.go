package endpoint

import (
	"context"
	"os"
	"testing"

	c "github.com/oguzhanf/fartex/internal/containment"
)

type fakeWindowsAPI struct {
	t                           *testing.T
	pid, agent                  uint32
	ticks                       uint64
	protected                   bool
	image                       [32]byte
	opens, stops, waits, closes int
}

func fakeWindows(t *testing.T) (*fakeWindowsAPI, c.ProcessIdentity) {
	pid := uint32(os.Getpid()) + 100
	id := c.ProcessIdentity{PID: pid, StartID: "133700000000000000", WorkloadDigest: [32]byte{5}, RecoveryProfileID: "registered"}
	return &fakeWindowsAPI{t: t, pid: pid, agent: pid + 1, ticks: 133700000000000000, image: id.WorkloadDigest}, id
}

func (a *fakeWindowsAPI) AgentPID() (uint32, error) { return a.agent, nil }
func (a *fakeWindowsAPI) OpenProcess(access uint32, inherit bool, pid uint32) (uintptr, error) {
	a.opens++
	if access != 0x101001 || inherit || a.pid != pid {
		a.t.Fatal("unexpected rights, inheritance or PID")
	}
	return 99, nil
}
func (a *fakeWindowsAPI) same(h uintptr) {
	if h != 99 || a.closes != 0 {
		a.t.Fatal("wrong or closed handle")
	}
}
func (a *fakeWindowsAPI) GetProcessId(h uintptr) (uint32, error)  { a.same(h); return a.pid, nil }
func (a *fakeWindowsAPI) CreationTicks(h uintptr) (uint64, error) { a.same(h); return a.ticks, nil }
func (a *fakeWindowsAPI) Workload(h uintptr) ([32]byte, string, bool, error) {
	a.same(h)
	return a.image, "registered", a.protected, nil
}
func (a *fakeWindowsAPI) TerminateProcess(h uintptr, _ uint32) error {
	a.same(h)
	a.stops++
	return nil
}
func (a *fakeWindowsAPI) WaitForExit(_ context.Context, h uintptr) error {
	a.same(h)
	a.waits++
	return nil
}
func (a *fakeWindowsAPI) CloseHandle(h uintptr) error { a.same(h); a.closes++; return nil }

func TestM6EndpointWindowsProcess(t *testing.T) {
	for _, name := range []string{"self", "agent", "unknown agent", "system"} {
		t.Run(name, func(t *testing.T) {
			a, _ := fakeWindows(t)
			switch name {
			case "self":
				a.pid = uint32(os.Getpid())
			case "agent":
				a.pid = a.agent
			case "unknown agent":
				a.agent = 0
			case "system":
				a.pid = 4
			}
			if _, err := (windowsProcesses{api: a}).OpenProcess(t.Context(), a.pid); err == nil || a.opens != 0 {
				t.Fatal("opened protected or unclassified process")
			}
		})
	}
	for _, name := range []string{"before identity", "PID mismatch", "zero ticks", "protected",
		"wrong PID", "wrong creation", "wrong image", "wrong profile", "new image", "new protection", "agent changed",
		"changed expected and image", "close twice", "exact"} {
		t.Run(name, func(t *testing.T) {
			a, expected := fakeWindows(t)
			p, err := (windowsProcesses{api: a}).OpenProcess(t.Context(), a.pid)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "PID mismatch":
				a.pid++
			case "zero ticks":
				a.ticks = 0
			case "protected":
				a.protected = true
			}
			if name != "before identity" {
				id, protected, err := p.Identity()
				switch name {
				case "PID mismatch", "zero ticks":
					if err == nil {
						t.Fatal("accepted invalid identity")
					}
				case "protected":
					if err == nil && !protected {
						t.Fatal("protected process marked eligible")
					}
				default:
					if err != nil || protected || id != expected {
						t.Fatal("identity mismatch", id, err)
					}
				}
			}
			switch name {
			case "wrong PID":
				expected.PID++
			case "wrong creation":
				expected.StartID = "133700000000000001"
			case "wrong image":
				expected.WorkloadDigest[0]++
			case "wrong profile":
				expected.RecoveryProfileID = "other"
			case "new image":
				a.image[0]++
			case "new protection":
				a.protected = true
			case "agent changed":
				a.agent = a.pid
			case "changed expected and image":
				a.image[0]++
				expected.WorkloadDigest = a.image
			case "close twice":
				if p.Close() != nil {
					t.Fatal("first close failed")
				}
			}
			err = p.TerminateAndWait(t.Context(), expected)
			if name == "exact" {
				if err != nil || p.TerminateAndWait(t.Context(), expected) == nil || a.stops != 1 || a.waits != 1 {
					t.Fatal("expected one termination and wait")
				}
			} else if err == nil || a.stops != 0 || a.waits != 0 {
				t.Fatal("unverified termination")
			}
			if err := p.Close(); (err != nil) != (name == "close twice") || a.closes != 1 || a.opens != 1 {
				t.Fatal("unexpected handle lifecycle")
			}
		})
	}
}
