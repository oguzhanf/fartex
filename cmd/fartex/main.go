package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/oguzhanf/fartex/internal/launcher"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	return launcher.New(launcher.ExecRunner{}, os.Stdout).Execute(ctx, os.Args[1:])
}
