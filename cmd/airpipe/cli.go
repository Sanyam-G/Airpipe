package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/p2p"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"golang.org/x/term"
)

const (
	defaultRelay     = "https://airpipe.sanyamgarg.com"
	latestReleaseAPI = "https://api.github.com/repos/Sanyam-G/Airpipe/releases/latest"
)

// cli is one invocation: the streams it reads and writes, its environment
// and the addresses it talks to. Tests build their own, so every command can
// run inside the test process against a local relay.
type cli struct {
	stdin io.Reader
	out   io.Writer // stdout
	errw  io.Writer // stderr
	env   func(string) string

	// o and e are the colours for stdout and stderr; empty when the stream
	// is not a terminal.
	o, e palette

	// stdinTTY says whether a question can be put to a person. outTTY and
	// errTTY say whether each stream is a terminal that redraws lines; a
	// terminal with TERM=dumb counts as not one.
	stdinTTY, outTTY, errTTY bool
	lines                    chan stdinLine

	// bar is the progress bar on stderr; busyWidth is the width of a status
	// line there that has no line end yet.
	bar       *progressLine
	busyWidth int
	// mu serialises writes that share the status line: an upload reports
	// progress from the HTTP client's goroutine.
	mu sync.Mutex

	// relay is the relay address: the default, AIRPIPE_RELAY or --relay.
	relay string
	// releaseAPI is where update reads the latest release from.
	releaseAPI string
	// execPath returns the path of the running binary, for update.
	execPath func() (string, error)
	// version is what this binary reports as its version.
	version string
	// sudo runs a shell script as root, for update (tests replace it).
	sudo func(script string, args ...string) error

	verbose bool
	// quiet leaves only results on stdout and errors on stderr.
	quiet bool
	// noQR leaves the QR code out of the ready screen.
	noQR bool
	// showLink prints the long link on the ready screen as well.
	showLink bool
	// firstMessageWait, when set, replaces how long download waits for a
	// sender's first frame (tests).
	firstMessageWait time.Duration
	// size, when set, replaces the terminal size (tests).
	size func() (cols, rows int)
}

func newCLI(stdin io.Reader, stdout, stderr io.Writer, env func(string) string) *cli {
	if env == nil {
		env = func(string) string { return "" }
	}
	c := &cli{
		stdin:      stdin,
		out:        stdout,
		errw:       stderr,
		env:        env,
		stdinTTY:   isTerminal(stdin),
		relay:      defaultRelay,
		releaseAPI: latestReleaseAPI,
		execPath:   os.Executable,
		version:    installedVersion(),
	}
	dumb := env("TERM") == "dumb"
	c.outTTY = isTerminal(stdout) && !dumb
	c.errTTY = isTerminal(stderr) && !dumb
	c.o = colourFor(stdout, env)
	c.e = colourFor(stderr, env)
	c.bar = newProgressLine(stderr, c.e, c.errTTY)
	if f, ok := stderr.(*os.File); ok && c.errTTY {
		c.bar.cols = func() int {
			if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
				return w
			}
			return 80
		}
	}
	c.sudo = c.runSudo
	if v := strings.TrimSpace(env("AIRPIPE_RELAY")); v != "" {
		c.relay = v
	}
	return c
}

// run executes one command line and returns the process exit status.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, env func(string) string) int {
	return newCLI(stdin, stdout, stderr, env).run(ctx, args)
}

func (c *cli) run(ctx context.Context, args []string) int {
	return c.report(c.dispatch(ctx, args))
}

// flagSet returns a flag set for one command with the flags every command
// takes, so they work before and after the command name.
func (c *cli) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&c.relay, "relay", c.relay, "")
	fs.BoolVar(&c.verbose, "verbose", c.verbose, "")
	fs.BoolVar(&c.quiet, "quiet", c.quiet, "")
	return fs
}

// helpRequest is returned by a command that was asked for its help.
type helpRequest struct{ topic string }

func (h helpRequest) Error() string { return "help requested" }

// parse reads flags from anywhere in args, not only before the first plain
// argument, and returns the plain arguments in order. Everything after "--"
// is a plain argument.
func (c *cli) parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var tail []string
	for i, a := range args {
		if a == "--" {
			args, tail = args[:i], args[i+1:]
			break
		}
	}
	var plain []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, helpRequest{topicFor(fs.Name())}
			}
			return nil, usagef(topicFor(fs.Name()), "%s", flagMessage(err))
		}
		if fs.NArg() == 0 {
			break
		}
		plain = append(plain, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return append(plain, tail...), nil
}

func topicFor(flagSetName string) string {
	if flagSetName == "airpipe" {
		return ""
	}
	return flagSetName
}

// flagMessage rewords the flag package's errors: flags are shown the way
// the help shows them.
func flagMessage(err error) string {
	msg := err.Error()
	if name, ok := strings.CutPrefix(msg, "flag provided but not defined: "); ok {
		return "unknown flag " + dashes(name)
	}
	if name, ok := strings.CutPrefix(msg, "flag needs an argument: "); ok {
		return dashes(name) + " needs a value"
	}
	return msg
}

// dashes prints a flag name with two dashes unless it is a single letter.
func dashes(name string) string {
	name = strings.TrimLeft(name, "-")
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}

func (c *cli) dispatch(ctx context.Context, args []string) error {
	if len(args) > 0 && (args[0] == "--version" || args[0] == "-v") {
		c.printVersion()
		return nil
	}
	fs := c.flagSet("airpipe")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return helpRequest{}
		}
		return commandErr("%s", flagMessage(err))
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return commandErr("no command given")
	}
	name, rest := rest[0], rest[1:]
	switch name {
	case "version":
		c.printVersion()
		return nil
	case "help":
		topic := ""
		if len(rest) > 0 {
			topic = rest[0]
		}
		if _, ok := helpTopics[topic]; !ok {
			return commandErr("no help for %q", transfer.Printable(topic))
		}
		return helpRequest{topic}
	case "send":
		return c.interruptible(ctx, func(ctx context.Context) error { return c.cmdSend(ctx, rest) })
	case "download":
		return c.interruptible(ctx, func(ctx context.Context) error { return c.cmdDownload(ctx, rest) })
	case "receive":
		return c.interruptible(ctx, func(ctx context.Context) error { return c.cmdReceive(ctx, rest) })
	case "update":
		return c.interruptible(ctx, func(ctx context.Context) error { return c.cmdUpdate(ctx, rest) })
	}
	return commandErr("unknown command %q", transfer.Printable(name))
}

func (c *cli) printVersion() {
	fmt.Fprintf(c.out, "airpipe %s (%s/%s)\n", c.version, runtime.GOOS, runtime.GOARCH)
}

// relayURL checks the relay address before anything is sent to it.
func (c *cli) relayURL() (string, error) {
	relay := strings.TrimRight(strings.TrimSpace(c.relay), "/")
	for _, scheme := range []string{"https://", "http://", "wss://", "ws://"} {
		if rest, ok := strings.CutPrefix(relay, scheme); ok && rest != "" {
			return relay, nil
		}
	}
	return "", usagef("", "the relay address %q must start with https:// or http://", transfer.Printable(c.relay))
}

// envBool reads a switch such as AIRPIPE_NO_P2P=1.
func (c *cli) envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(c.env(name))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// p2pOptions merges the --no-p2p flag with AIRPIPE_NO_P2P and AIRPIPE_STUN.
func (c *cli) p2pOptions(noP2PFlag bool) (transfer.P2POptions, error) {
	stun, err := p2p.ParseSTUN(c.env("AIRPIPE_STUN"))
	if err != nil {
		return transfer.P2POptions{}, usagef("", "AIRPIPE_STUN: %v", err)
	}
	return transfer.P2POptions{NoP2P: noP2PFlag || c.envBool("AIRPIPE_NO_P2P"), STUN: stun}, nil
}
