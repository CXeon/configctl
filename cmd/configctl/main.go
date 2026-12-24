// Command configctl compiles the centralized Git configuration repository
// and publishes immutable releases to etcd using the v1 distribution protocol.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/CXeon/configctl/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(cli.DefaultApp().Run(ctx, os.Args[1:]))
}
