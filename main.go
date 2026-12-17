package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, "Usage: forgecheck compare [--json] [--hash-assets] GITHUB_URL FORGEJO_URL")
		fmt.Fprintln(out, "       forgecheck demo [--json]")
		return 0
	}

	mode := args[0]
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	flags.SetOutput(stderr)
	asJSON := flags.Bool("json", false, "write a JSON report")
	timeout := 5 * time.Minute
	hashAssets := false
	switch mode {
	case "compare":
		flags.BoolVar(&hashAssets, "hash-assets", false, "download release assets and compare SHA-256")
		flags.DurationVar(&timeout, "timeout", timeout, "maximum time for the comparison")
	case "demo":
	default:
		fmt.Fprintln(stderr, "Unknown command. Run forgecheck --help.")
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	var report Report
	switch mode {
	case "compare":
		if flags.NArg() != 2 || timeout <= 0 {
			fmt.Fprintln(stderr, "Usage: forgecheck compare [--json] [--hash-assets] GITHUB_URL FORGEJO_URL")
			return 2
		}
		source, err := newRemote(flags.Arg(0), true, os.Getenv("GITHUB_TOKEN"))
		if err != nil {
			fmt.Fprintln(stderr, "GitHub:", err)
			return 2
		}
		target, err := newRemote(flags.Arg(1), false, os.Getenv("FORGEJO_TOKEN"))
		if err != nil {
			fmt.Fprintln(stderr, "Forgejo:", err)
			return 2
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		report = audit(ctx, source, target, hashAssets)
	case "demo":
		if flags.NArg() != 0 {
			fmt.Fprintln(stderr, "Usage: forgecheck demo [--json]")
			return 2
		}
		source, target := demoRepos()
		report = audit(ctx, source, target, true)
		report.Demo = true
	}

	var err error
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		err = enc.Encode(report)
	} else {
		err = printReport(out, report)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if !report.Complete {
		return 2
	}
	if len(report.Findings) != 0 {
		return 1
	}
	return 0
}
