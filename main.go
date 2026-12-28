package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/setup"
	"github.com/soadmized/vpsetuper/internal/zsh"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(args) == 2 && args[0] == apt.GuardProcess {
		err := apt.CheckTransaction(args[1], os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)

			return 1
		}

		return 0
	}

	if len(args) == 2 && args[0] == zsh.UserProcess {
		err := zsh.RunUserProcess(ctx, args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)

			return 1
		}

		return 0
	}

	username, proceed, code := parseFlags(args, os.Stderr)
	if !proceed {
		return code
	}

	err := setup.Run(ctx, username, os.Stdin, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vpsetuper:", err)

		return 1
	}

	return 0
}

func parseFlags(args []string, output io.Writer) (string, bool, int) {
	flags := flag.NewFlagSet("vpsetuper", flag.ContinueOnError)
	flags.SetOutput(output)

	username := flags.String("user", "", "account to configure for Oh My Zsh (default: sudo caller or root)")

	flags.Usage = func() {
		fmt.Fprintln(output, "Usage: vpsetuper [--user account]")
		fmt.Fprintln(output, "Read the hostname from stdin and configure this VPS.")
		flags.PrintDefaults()
	}

	err := flags.Parse(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", false, 0
		}

		return "", false, 2
	}

	if flags.NArg() != 0 {
		flags.Usage()

		return "", false, 2
	}

	return *username, true, 0
}
