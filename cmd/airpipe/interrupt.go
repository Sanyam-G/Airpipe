package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// exitInterrupted is the status a shell reports for a command ended by
// Ctrl+C (128 + SIGINT).
const exitInterrupted = 130

// interruptGrace is how long a command gets, after the signal, to close its
// connections and remove what it was writing.
const interruptGrace = 5 * time.Second

// runInterruptible runs cmd with a context that SIGINT or SIGTERM cancels.
// Cancelling closes the relay socket and the direct connection, so the relay
// closes the other side with a reason, the command returns, and its deferred cleanup
// removes partial files. interrupted reports that a signal ended the run. A
// second signal ends the process at once.
func runInterruptible(cmd func(ctx context.Context) error) (interrupted bool, err error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	done := make(chan error, 1)
	go func() { done <- cmd(ctx) }()

	select {
	case err := <-done:
		// A command that failed because the signal closed its connections
		// was interrupted; one that finished first simply finished.
		return err != nil && ctx.Err() != nil, err
	case <-ctx.Done():
	}
	stop() // from here a signal has its default effect
	select {
	case <-done:
	case <-time.After(interruptGrace):
	}
	return true, nil
}

// stdinLines carries lines typed at a prompt. One goroutine reads stdin for
// the life of the process, so a prompt can be abandoned without leaving a
// second reader behind.
var stdinLines chan stdinLine

type stdinLine struct {
	text string
	err  error
}

// readLine returns the next line from stdin, or the context's error when it
// is cancelled first.
func readLine(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if stdinLines == nil {
		stdinLines = make(chan stdinLine)
		go func() {
			in := bufio.NewReader(os.Stdin)
			for {
				text, err := in.ReadString('\n')
				stdinLines <- stdinLine{text, err}
				if err != nil {
					return
				}
			}
		}()
	}
	select {
	case l := <-stdinLines:
		return l.text, l.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func printInterrupted() {
	fmt.Fprintf(os.Stderr, "\n\n  %sInterrupted.%s\n\n", colorDim, colorReset)
}
