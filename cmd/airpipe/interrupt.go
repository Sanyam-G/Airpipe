package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// interruptGrace is how long a command gets, after the signal, to close its
// connections and remove what it was writing.
const interruptGrace = 5 * time.Second

// signalContext returns a context that SIGINT or SIGTERM cancels. After the
// first signal the default handling is back, so a second one ends the
// process at once.
func signalContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

// runInterruptible runs cmd until it returns or ctx is cancelled. Cancelling
// closes the relay socket and the direct connection, so the relay closes the
// other side with a reason, the command returns, and its deferred cleanup
// removes partial files. interrupted reports that the cancellation ended the
// run.
func runInterruptible(ctx context.Context, cmd func(ctx context.Context) error) (interrupted bool, err error) {
	done := make(chan error, 1)
	go func() { done <- cmd(ctx) }()

	select {
	case err := <-done:
		// A command that failed because the signal closed its connections
		// was interrupted; one that finished first simply finished.
		return err != nil && ctx.Err() != nil, err
	case <-ctx.Done():
	}
	select {
	case <-done:
	case <-time.After(interruptGrace):
	}
	return true, nil
}

// interruptible runs a command and turns a cancelled run into errInterrupted.
func (c *cli) interruptible(ctx context.Context, cmd func(ctx context.Context) error) error {
	interrupted, err := runInterruptible(ctx, cmd)
	if interrupted {
		return errInterrupted
	}
	return err
}

type stdinLine struct {
	text string
	err  error
}

// readLine returns the next line from stdin, or the context's error when it
// is cancelled first. One goroutine reads stdin for the life of the cli, so
// a prompt can be abandoned without leaving a second reader behind.
func (c *cli) readLine(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.lines == nil {
		c.lines = make(chan stdinLine)
		go func() {
			in := bufio.NewReader(c.stdin)
			for {
				text, err := in.ReadString('\n')
				c.lines <- stdinLine{text, err}
				if err != nil {
					// Closed, so a later prompt reads end of input again
					// instead of waiting.
					close(c.lines)
					return
				}
			}
		}()
	}
	select {
	case l, ok := <-c.lines:
		if !ok {
			return "", io.EOF
		}
		return l.text, l.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
