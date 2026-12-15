package launcher

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oguzhanf/fartex/internal/release"
)

// DeploymentOptions separates user selectors from independently supplied
// observations and trust inputs. The CLI cannot supply its own survey or root.
type DeploymentOptions struct {
	Profile, Engine, Bundle string
	Port                    int
	K8s, ConfirmPodman      bool
	Survey                  DeploymentSurvey
	Trust                   release.VerifyRequest
}

type EngineSurvey struct {
	Installed, Running, Compatible, Allowed, Compose bool
	Architecture                                     string
	Memory                                           uint64
}

type DeploymentSurvey struct {
	Docker, Podman                    EngineSurvey
	Rootless, Virtualization, LinuxVM bool
	Disk                              uint64
	Lock, ExistingProfile             string
	Questions                         int // wizard questions already asked, excluding fallback confirmation
	CanBind                           func(host string, port int) bool
	Reachable                         func(context.Context, string) bool
}

type DeploymentPlan struct {
	Scope, Profile, Engine, Architecture string
	LinuxVM, Offline                     bool
	Release                              release.VerifiedRelease
	RequiredDisk, RequiredMemory         uint64
	Port, Questions                      int
	Media                                string
	Actions                              []string
}

type DeploymentError struct{ Code, Cause, Fix string }

func (e *DeploymentError) Error() string { return e.Cause + " " + e.Fix }

// ParseDeploymentOptions accepts only the provisional planner's selectors.
// Legacy install and up continue to use their own parsers.
func ParseDeploymentOptions(args []string) (DeploymentOptions, error) {
	o := DeploymentOptions{Profile: "kit", Port: defaultPort}
	bad := errors.New("invalid or conflicting deployment options")
	seen := map[string]bool{}
	for len(args) > 0 {
		name, value, hasValue := strings.Cut(args[0], "=")
		args = args[1:]
		if seen[name] {
			return DeploymentOptions{}, bad
		}
		seen[name] = true
		if name == "--k8s" {
			if hasValue {
				return DeploymentOptions{}, bad
			}
			o.K8s = true
			continue
		}
		if !hasValue && len(args) > 0 {
			value, args = args[0], args[1:]
		}
		if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
			return DeploymentOptions{}, bad
		}
		switch name {
		case "--profile":
			o.Profile = value
		case "--engine":
			o.Engine = value
		case "--bundle":
			o.Bundle = value
		case "--port":
			var ok bool
			if o.Port, ok = parsePort(value); !ok {
				return DeploymentOptions{}, bad
			}
		default:
			return DeploymentOptions{}, bad
		}
	}
	if o.K8s && !seen["--profile"] {
		o.Profile = "cluster"
	}
	if !o.valid() {
		return DeploymentOptions{}, bad
	}
	return o, nil
}

func (o DeploymentOptions) valid() bool {
	return (o.Profile == "kit" || o.Profile == "team" || o.Profile == "cluster") &&
		(!o.K8s || o.Profile == "cluster") && (o.Engine == "" || o.Engine == "docker" || o.Engine == "podman") &&
		validPort(o.Port) && (!o.ConfirmPodman || o.Engine == "")
}

// PlanDeployment checks a supplied read-only survey. A successful synthetic
// Task 2 receipt is never an authorization to run a launcher or import images.
func (l *Launcher) PlanDeployment(ctx context.Context, o DeploymentOptions) (DeploymentPlan, error) {
	refuse := func(code, cause, fix string) (DeploymentPlan, error) {
		return DeploymentPlan{}, &DeploymentError{code, cause, fix}
	}
	if err := ctx.Err(); err != nil {
		return DeploymentPlan{}, err
	}
	if !o.valid() {
		return refuse("options", "Invalid deployment options.", "Check the profile, port and engine.")
	}
	if o.Profile != "kit" {
		return refuse("profile", "This deployment profile is not available in this build.", "Use Kit on a new local target.")
	}
	s := o.Survey
	if s.ExistingProfile != "" && s.ExistingProfile != o.Profile {
		return refuse("profile", "An in-place profile change requires migration.", "Use a verified export and restore on a compatible target.")
	}
	if s.Lock != "free" {
		return refuse("lock", "The deployment lock is active, stale or unknown.", "Reconcile the previous installation journal before retrying.")
	}
	if l.hostOS() == "windows" || l.hostOS() == "darwin" {
		if !s.Virtualization {
			return refuse("virtualization", "Virtualization is unavailable.", "Ask the host administrator to enable virtualization.")
		}
		if !s.LinuxVM {
			return refuse("vm", "The Linux VM is not ready.", "Start the approved Linux VM.")
		}
	}
	if l.hostOS() != "linux" {
		return refuse("platform", "Only Linux fixture media is available.", "Use a Linux fixture host.")
	}
	engine, observed := "docker", s.Docker
	if o.Engine == "podman" || o.ConfirmPodman {
		engine, observed = "podman", s.Podman
	}
	if s.Questions < 0 || s.Questions > 5 || o.ConfirmPodman && s.Questions == 5 {
		return refuse("prompt-limit", "The wizard question budget is exceeded.", "Supply the engine choice before starting the wizard.")
	}
	if o.ConfirmPodman {
		s.Questions++
	}
	switch {
	case !observed.Installed:
		return refuse("runtime-installed", "The selected engine is missing.", "Install the selected engine or confirm rootless Podman.")
	case !observed.Running:
		return refuse("runtime-running", "The selected engine is stopped.", "Start the selected engine.")
	case !observed.Compatible:
		return refuse("runtime-compatible", "The engine is incompatible.", "Select a supported engine version.")
	case !observed.Allowed:
		return refuse("runtime-rights", "The account lacks engine access.", "Use an account authorized for this engine.")
	case engine == "podman" && !s.Rootless:
		return refuse("rootless", "Rootless Podman is unavailable.", "Configure rootless Podman for this account.")
	case !observed.Compose:
		return refuse("compose-available", "No verified Compose provider is available.", "Install a supported Compose provider.")
	case observed.Architecture != l.hostArch() || observed.Architecture != "amd64" && observed.Architecture != "arm64":
		return refuse("architecture", "The engine CPU does not match the supported host CPU.", "Select a matching native engine.")
	case s.Disk < requiredDisk:
		return refuse("disk-space", "Insufficient local storage.", "Provide at least 20 GiB of free space.")
	case observed.Memory < minimumMemory:
		return refuse("memory", "Insufficient engine memory.", "Allocate 8 GiB to the engine.")
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		if s.CanBind == nil || !s.CanBind(host, o.Port) {
			return refuse("port-free", "The portal port is unavailable on "+host+".", "Choose a port free on both loopback addresses.")
		}
	}
	r := o.Trust
	verified, err := release.VerifyRelease(ctx, r)
	if err != nil || verified.Recovery || r.Profile != o.Profile || r.Arch != observed.Architecture || r.OS != l.hostOS() {
		return refuse("release", "Release trust, freshness or platform verification failed.", "Provide a current trusted release for this platform and profile.")
	}
	p := DeploymentPlan{Scope: "local", Profile: o.Profile, Engine: engine, Architecture: observed.Architecture, LinuxVM: s.LinuxVM, Offline: o.Bundle != "", Release: verified, RequiredDisk: requiredDisk, RequiredMemory: minimumMemory, Port: o.Port, Questions: s.Questions, Actions: []string{"stage", "pull", "start"}}
	if p.Offline {
		// Schema 1 enforces a canonical bundle sibling for every launcher.
		p.Media = strings.Replace(verified.Launcher, "fartex-launcher-", "fartex-bundle-", 1)
		if o.Bundle != filepath.Join(r.Candidate, p.Media) {
			return refuse("release", "The bundle is outside the verified selection.", "Choose the matching verified bundle.")
		}
		p.Actions[1] = "load"
	} else {
		if s.Reachable == nil || !s.Reachable(ctx, "dns") {
			return refuse("dns", "Registry DNS resolution failed.", "Check DNS or use verified offline media.")
		}
		if !s.Reachable(ctx, "registry") {
			return refuse("registry", "The registry is unreachable.", "Check connectivity or use verified offline media.")
		}
	}
	if err := ctx.Err(); err != nil {
		return DeploymentPlan{}, err
	}
	return p, nil
}

// kitDeployment exercises journal recovery through an injected fixture only.
// No native adapter accepts these synthetic actions.
type kitDeployment struct {
	plan   DeploymentPlan
	home   string
	after  func(int, string)
	target interface {
		Owner(string) string
		Create(string, string) error
		Remove(string, string) error
		Healthy() bool
	}
}

func (d kitDeployment) Preflight() error {
	middle := "pull"
	if d.plan.Offline {
		middle = "load"
	}
	if d.home == "" || d.target == nil || d.plan.Release.Digest == "" || d.plan.Profile != "kit" || d.plan.Scope != "local" || !slices.Equal(d.plan.Actions, []string{"stage", middle, "start"}) {
		return errors.New("invalid Kit fixture plan")
	}
	return nil
}

func (d kitDeployment) owner() string {
	return fmt.Sprintf("%s/%s/%s/%d/%t", d.home, d.plan.Release.Digest, d.plan.Engine, d.plan.Port, d.plan.Offline)
}
func (d kitDeployment) Status() bool {
	if d.Preflight() != nil {
		return false
	}
	for _, op := range d.plan.Actions {
		if d.target.Owner(op) != d.owner() {
			return false
		}
	}
	return d.target.Healthy()
}

func (d kitDeployment) open() (*journal, error) {
	if err := d.Preflight(); err != nil {
		return nil, err
	}
	j, err := openJournal(d.home, "kit-fixture.jsonl")
	if err != nil {
		return nil, err
	}
	j.after = d.after
	for i, step := range j.pending() {
		if i >= len(d.plan.Actions) || step.Op != d.plan.Actions[i] || step.Key != d.owner() {
			return nil, errors.New("journal does not match the deployment")
		}
	}
	return j, nil
}

func (d kitDeployment) Apply() error {
	j, err := d.open()
	if err != nil {
		return err
	}
	defer j.close()
	pending := j.pending()
	for i, op := range d.plan.Actions {
		owner := d.target.Owner(op)
		if owner != "" && (i >= len(pending) || owner != d.owner()) {
			return errors.New("existing resource is outside this attempt")
		}
		if i < len(pending) && pending[i].Done {
			if owner == "" {
				return errors.New("previously created resource is missing")
			}
			continue
		}
		id, err := j.begin(op, d.owner(), nil)
		if err != nil {
			return err
		}
		if owner == "" {
			if err := d.target.Create(op, d.owner()); err != nil {
				return err
			}
		}
		if d.target.Owner(op) != d.owner() {
			return errors.New("creation ownership check failed")
		}
		if err := j.done(id); err != nil {
			return err
		}
	}
	if !d.Status() {
		return errors.New("Kit health check failed")
	}
	return j.complete()
}

func (d kitDeployment) Rollback() error {
	j, err := d.open()
	if err != nil {
		return err
	}
	defer j.close()
	if !j.incomplete() {
		return nil
	}
	for _, step := range slices.Backward(j.pending()) {
		if owner := d.target.Owner(step.Op); owner != "" {
			if owner != step.Key {
				return errors.New("rollback ownership changed")
			}
			if err := d.target.Remove(step.Op, step.Key); err != nil {
				return err
			}
			if d.target.Owner(step.Op) != "" {
				return errors.New("resource remains after rollback")
			}
		}
		if err := j.undone(step.ID); err != nil {
			return err
		}
	}
	return j.rolledBack()
}
