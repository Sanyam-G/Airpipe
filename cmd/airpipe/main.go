package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/Sanyam-G/Airpipe/v5/internal/p2p"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

const defaultRelay = "https://airpipe.sanyamgarg.com"

// buildVersion is set via -ldflags at build time.
var buildVersion = "dev"

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Printf("airpipe %s (%s/%s)\n", buildVersion, runtime.GOOS, runtime.GOARCH)
			return
		}
	}

	defaultRelayURL := defaultRelay
	if env := strings.TrimSpace(os.Getenv("AIRPIPE_RELAY")); env != "" {
		defaultRelayURL = env
	}
	relay := flag.String("relay", defaultRelayURL, "Relay server URL (or set AIRPIPE_RELAY)")
	flag.Parse()
	args := flag.Args()

	if len(args) < 1 {
		printUsage()
		os.Exit(1)
	}

	var run func(ctx context.Context) error
	switch args[0] {
	case "send":
		if len(args) < 2 {
			fmt.Println("Usage: airpipe send [--stay-open] [--no-p2p] [--mode p2p|mailbox] <file> [file2...]")
			os.Exit(1)
		}
		run = func(ctx context.Context) error { return cmdSend(ctx, *relay, args[1:]) }
	case "receive":
		stayOpen, noP2P, rest := parseReceiveFlags(args[1:])
		dir := "."
		if len(rest) >= 1 {
			dir = rest[0]
		}
		run = func(ctx context.Context) error { return cmdReceive(ctx, *relay, dir, stayOpen, noP2P) }
	case "download":
		if len(args) < 2 {
			fmt.Println("Usage: airpipe download [--stay-open] [--no-p2p] <WORD WORD WORD WORD NN> [dir]")
			os.Exit(1)
		}
		run = func(ctx context.Context) error { return cmdDownload(ctx, *relay, args[1:]) }
	case "update":
		// update replaces the binary; it keeps the default signal handling.
		if err := cmdUpdate(); err != nil {
			exitWithError(err)
		}
		return
	case "help", "--help", "-h":
		printHelp()
		return
	default:
		fmt.Printf("Unknown command: %s\n\n", args[0])
		printUsage()
		os.Exit(1)
	}

	interrupted, err := runInterruptible(run)
	if interrupted {
		printInterrupted()
		os.Exit(exitInterrupted)
	}
	if err != nil {
		exitWithError(err)
	}
}

func exitWithError(err error) {
	// Errors can quote the other side or the relay; show control bytes escaped.
	fmt.Fprintf(os.Stderr, "\n  %s✗ Error: %s%s\n\n", colorRed, transfer.EscapeControls(err.Error()), colorReset)
	os.Exit(1)
}

// parseReceiveFlags pulls the flags shared by receive and download out of args.
func parseReceiveFlags(args []string) (stayOpen, noP2P bool, rest []string) {
	for _, a := range args {
		switch a {
		case "--stay-open":
			stayOpen = true
		case "--no-p2p":
			noP2P = true
		default:
			rest = append(rest, a)
		}
	}
	return stayOpen, noP2P, rest
}

// p2pOptions merges the --no-p2p flag with AIRPIPE_NO_P2P and AIRPIPE_STUN.
func p2pOptions(noP2PFlag bool) (transfer.P2POptions, error) {
	stun, err := p2p.ParseSTUN(os.Getenv("AIRPIPE_STUN"))
	if err != nil {
		return transfer.P2POptions{}, fmt.Errorf("AIRPIPE_STUN: %w", err)
	}
	noP2P := noP2PFlag
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AIRPIPE_NO_P2P"))) {
	case "1", "true", "yes", "on":
		noP2P = true
	}
	return transfer.P2POptions{NoP2P: noP2P, STUN: stun}, nil
}
