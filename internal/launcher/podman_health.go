package launcher

import (
	"context"
	"regexp"
	"strings"
	"time"
)

var containerID = regexp.MustCompile("^[a-f0-9]{12,64}$")

func (l *Launcher) watchPodmanHealth(ctx context.Context, home string) func() {
	if !l.isPodman() {
		return func() {}
	}
	inst, _ := loadInstallation(home)
	return l.startPodmanHealthChecks(ctx, inst)
}

// Podman normally schedules health checks with systemd. During startup the
// launcher runs the container's configured checks so Compose can wait for a
// healthy dependency even on a Podman host without timers. Engine health state
// and the application's readiness endpoint still determine startup success.
func (l *Launcher) startPodmanHealthChecks(ctx context.Context, inst installation) func() {
	if !l.isPodman() || inst.state == nil || inst.state.InstallID == "" {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			result := l.probeContainer(ctx, "ps", "--no-trunc", "--format", "{{.ID}}",
				"--filter", "status=running", "--filter", "label="+composeProjectLabel,
				"--filter", "label="+installOwnerLabel+"="+inst.state.InstallID)
			if result.ok() {
				for _, id := range strings.Fields(result.stdout) {
					if ctx.Err() != nil {
						return
					}
					if containerID.MatchString(id) {
						l.probeContainer(ctx, "healthcheck", "run", id)
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
