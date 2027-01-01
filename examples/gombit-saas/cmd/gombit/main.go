package main

import (
	"context"
	"fmt"
	"os"

	"github.com/gombit-dev/gombit/cli"

	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/plans"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

func main() {
	ctx, stop := cli.SignalContext(context.Background())
	defer stop()

	root := cli.NewRoot(os.Stdout, os.Stderr)
	cli.AddCommand(root, gombit.Command(plans.Open))
	if err := cli.ExecuteRoot(ctx, root, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(cli.ExitCode(err))
	}
}
