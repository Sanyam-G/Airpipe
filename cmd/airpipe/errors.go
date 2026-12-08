package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"unicode"
	"unicode/utf8"

	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/gorilla/websocket"
)

// Exit statuses. Scripts can tell the cases apart without reading text.
const (
	exitOK          = 0
	exitError       = 1   // anything not listed below
	exitUsage       = 2   // wrong flags or arguments, a path that does not exist
	exitNotFound    = 3   // no transfer for the passphrase, it expired, or nobody joined in time
	exitRelay       = 4   // the relay is unreachable, refused the request or speaks another version
	exitTooLarge    = 5   // larger than the relay stores, or the relay is full
	exitPeerGone    = 6   // the other side disconnected before the transfer finished
	exitInterrupted = 130 // Ctrl+C (128 + SIGINT)
)

// cliError is a failure with its exit status and the sentence shown for it.
// cause is the underlying error, printed only with --verbose.
type cliError struct {
	code  int
	msg   string
	cause error
	// topic is the command whose help applies to a usage error.
	topic string
	// showUsage adds the list of commands to a usage error.
	showUsage bool
}

func (e *cliError) Error() string { return e.msg }
func (e *cliError) Unwrap() error { return e.cause }

// usagef is an error in how the command was called. topic is the command
// name, or "" for the top level.
func usagef(topic, format string, a ...any) error {
	return &cliError{code: exitUsage, msg: fmt.Sprintf(format, a...), topic: topic}
}

// commandErr is a usage error about the command name itself; the list of
// commands is printed with it.
func commandErr(format string, a ...any) error {
	return &cliError{code: exitUsage, msg: fmt.Sprintf(format, a...), showUsage: true}
}

// failf is a failure with a known exit status. cause may be nil.
func failf(code int, cause error, format string, a ...any) error {
	return &cliError{code: code, msg: fmt.Sprintf(format, a...), cause: cause}
}

var errInterrupted = &cliError{code: exitInterrupted, msg: "Interrupted."}

// roomFullText is the message for a room that already has its two clients.
const roomFullText = "Someone else is already receiving this transfer."

// classify gives every error an exit status and a sentence.
func classify(err error) *cliError {
	var ce *cliError
	if errors.As(err, &ce) {
		return ce
	}
	var closeErr *websocket.CloseError
	switch {
	case errors.Is(err, context.Canceled):
		return errInterrupted
	case errors.Is(err, transfer.ErrReceiverLeft):
		return &cliError{code: exitPeerGone, cause: err,
			msg: "The receiver disconnected before the transfer finished. Run the send again when they are ready."}
	case errors.Is(err, transfer.ErrSenderLeft):
		return &cliError{code: exitPeerGone, cause: err,
			msg: "The sender disconnected before the transfer finished. Nothing was saved; ask them to send again."}
	case errors.As(err, &closeErr) && closeErr.Text == "peer disconnected":
		return &cliError{code: exitPeerGone, cause: err,
			msg: "The other side disconnected before the transfer finished. Nothing was saved; run the transfer again."}
	case errors.As(err, &closeErr) && closeErr.Text == "room full":
		return &cliError{code: exitError, cause: err,
			msg: roomFullText}
	case errors.Is(err, transfer.ErrNoSender):
		return &cliError{code: exitNotFound, cause: err,
			msg: "No transfer found for that passphrase: nothing was sent to this side. The sender may have closed, or a word is mistyped."}
	case transfer.IsConnectionError(err):
		return &cliError{code: exitPeerGone, cause: err,
			msg: "The connection closed before the transfer finished: the other side or the relay went away. Run the transfer again."}
	case errors.Is(err, errRelayStalled):
		return &cliError{code: exitRelay, cause: err,
			msg: "The relay stopped responding. Try again in a minute, or use another relay with --relay."}
	}
	return &cliError{code: exitError, msg: sentence(err.Error())}
}

// sentence starts a message with a capital letter.
func sentence(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// unreachable is the error for a relay that did not answer at all.
func unreachable(relay string, cause error) error {
	hint := "Check the address and your connection, or name another relay with --relay."
	var dnsErr *net.DNSError
	if errors.As(cause, &dnsErr) {
		hint = "The host name did not resolve. Check the address, or name another relay with --relay."
	}
	return failf(exitRelay, cause, "Could not reach the relay at %s. %s", relay, hint)
}

// report prints what a command returned and gives the exit status.
func (c *cli) report(err error) int {
	if err == nil {
		return exitOK
	}
	var help helpRequest
	if errors.As(err, &help) {
		c.printHelp(help.topic)
		return exitOK
	}
	ce := classify(err)
	// Errors can quote the other side or the relay; show control bytes escaped.
	msg := transfer.EscapeControls(ce.msg)
	switch ce.code {
	case exitInterrupted:
		c.clearStatus()
		if c.errTTY {
			fmt.Fprintf(c.errw, "\n  %sInterrupted.%s\n\n", c.e.dim, c.e.reset)
		} else {
			fmt.Fprintln(c.errw, "Interrupted.")
		}
		return ce.code
	case exitUsage:
		name := "airpipe"
		if ce.topic != "" {
			name += " " + ce.topic
		}
		fmt.Fprintf(c.errw, "%s: %s\n", name, msg)
		if ce.showUsage {
			fmt.Fprint(c.errw, "\n"+c.render(c.e, usageText)+"\n")
		}
		fmt.Fprintf(c.errw, "Run %s%s --help%s for details.\n", c.e.bold, name, c.e.reset)
		return ce.code
	}
	c.clearStatus()
	cause := ""
	if c.verbose && ce.cause != nil {
		cause = transfer.EscapeControls(ce.cause.Error())
	}
	if !c.errTTY {
		// One line, so a log or a script gets the whole error.
		fmt.Fprintf(c.errw, "Error: %s\n", msg)
		if cause != "" {
			fmt.Fprintf(c.errw, "Cause: %s\n", cause)
		}
		return ce.code
	}
	fmt.Fprintf(c.errw, "\n  %s✗ %s%s\n", c.e.red, msg, c.e.reset)
	if cause != "" {
		fmt.Fprintf(c.errw, "  %scause: %s%s\n", c.e.dim, cause, c.e.reset)
	}
	fmt.Fprintln(c.errw)
	return ce.code
}
