package launcher

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

func runProcessTree(ctx context.Context, cmd *exec.Cmd) error {
	// The default Cancel kills only the immediate child. Keep watching the
	// context until Wait has also finished draining the pipes, since the
	// command can exit while its descendants keep those pipes open.
	cmd.Cancel = nil
	cmd.WaitDelay = time.Second
	tree, err := startProcessTree(cmd)
	if err != nil {
		return err
	}
	defer tree.close()
	terminated := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(terminated)
		if err := tree.kill(); err != nil {
			_ = cmd.Process.Kill()
		}
	})
	err = cmd.Wait()
	if !stop() {
		<-terminated
		return errors.Join(err, ctx.Err())
	}
	if err != nil {
		// In particular, a pipe timeout can precede the command deadline.
		_ = tree.kill()
	}
	return err
}
