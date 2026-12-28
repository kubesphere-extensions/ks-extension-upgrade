package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kubesphere-extensions/upgrade/pkg/crds"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stderr, crds.Upgrade)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, output io.Writer, upgrade func(context.Context, string, func(string, ...interface{})) error) int {
	flags := flag.NewFlagSet("crd-upgrade", flag.ContinueOnError)
	flags.SetOutput(output)
	timeout := flags.Duration("timeout", 5*time.Minute, "total timeout for CRD apply and Established waiting")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		fmt.Fprintln(output, "expected no positional arguments and a positive --timeout")
		return 1
	}
	action := getenv("HOOK_ACTION")
	if action != "install" && action != "upgrade" {
		fmt.Fprintf(output, "unsupported HOOK_ACTION %q: expected install or upgrade\n", action)
		return 1
	}
	chartPath := getenv("CHART_PATH")
	if chartPath == "" {
		fmt.Fprintln(output, "CHART_PATH is required")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	logger := log.New(output, "", log.LstdFlags|log.LUTC)
	logger.Printf("CRD hook: action=%s release=%q", action, getenv("RELEASE_NAME"))
	if err := upgrade(ctx, chartPath, logger.Printf); err != nil {
		logger.Printf("CRD hook failed: %v", err)
		return 1
	}
	logger.Printf("CRD hook completed")
	return 0
}
