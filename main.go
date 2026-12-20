package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/cockroachdb/errors"

	"github.com/soadmized/vpsetuper/internal/setup"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	flags := flag.NewFlagSet("vpsetuper", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	username := flags.String("user", "", "account to configure for Oh My Zsh (default: sudo caller or root)")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: vpsetuper [--user account]")
		fmt.Fprintln(os.Stderr, "Read the hostname from stdin and configure this VPS.")
		flags.PrintDefaults()
	}
	if len(args) == 2 && args[0] == setup.UserProcess {
		if err := setup.RunUserProcess(ctx, args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if err := setup.Run(ctx, *username, os.Stdin, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "vpsetuper:", err)
		return 1
	}
	return 0
}
