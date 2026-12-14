package launcher

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
)

// StreamRunner runs a program with its standard input and output connected to
// streams. Backups use it for data that can be larger than memory.
type StreamRunner interface {
	RunStream(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) (stderr string, exitCode int, err error)
}

// scrubbedEnv removes the variables that would change what Compose does.
type engineContextKey struct{}

func (r containerRuntime) context(ctx context.Context) context.Context {
	return context.WithValue(ctx, engineContextKey{}, r)
}

func engineEnv(ctx context.Context) []string {
	engine, ok := ctx.Value(engineContextKey{}).(containerRuntime)
	if !ok {
		return nil
	}
	environ := os.Environ()
	env := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == "FARTEX_PORT" || key == "FARTEX_VERSION" || key == "FARTEX_DB_PASSWORD" ||
			key == "FARTEX_ENDPOINT_ADDRESS" || key == "FARTEX_ENDPOINT_BIND" ||
			key == "FARTEX_REACH_APPROVAL_GID" || key == "PODMAN_COMPOSE_PROVIDER" || strings.HasPrefix(key, "COMPOSE_") {
			continue
		}
		env = append(env, entry)
	}
	if engine.provider != "" {
		env = append(env, "PODMAN_COMPOSE_PROVIDER="+engine.provider)
	}
	return env
}

func (ExecRunner) RunStream(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = engineEnv(ctx)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	err := runProcessTree(ctx, cmd)
	if err == nil {
		return stderr.String(), 0, nil
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return stderr.String(), exitError.ExitCode(), err
	}
	return stderr.String(), -1, err
}

// streamCommand runs the container runtime with streams.
func (l *Launcher) streamCommand(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) commandResult {
	runner, ok := l.runner.(StreamRunner)
	if !ok {
		return commandResult{exitCode: -1, err: errors.New("this runner cannot stream")}
	}
	if l.runtime.path == "" || (l.isPodman() && len(args) > 0 && args[0] == "compose" && l.runtime.provider == "") {
		return commandResult{exitCode: -1, err: errors.New("the container engine or its Compose provider is unavailable")}
	}
	stderr, code, err := runner.RunStream(l.runtime.context(ctx), stdin, stdout, l.runtime.path, args...)
	return commandResult{stderr: stderr, exitCode: code, err: err}
}
