// Command navilinks runs the fxdrome and grabsong link handlers. See package app.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/quite-frasmotic/navilinks/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	os.Exit(app.Run(ctx, os.Getenv, os.Args[1:]))
}
