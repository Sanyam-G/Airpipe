package main

import (
	"fmt"
	"strings"
)

// Help texts. {b}, {d} and {/} switch bold, dim and plain; they are removed
// when the stream has no colour.

const usageText = `Usage
  {b}airpipe send{/} [flags] <file or folder>...
  {b}airpipe download{/} [flags] [WORD WORD WORD WORD NN] [dir]
  {b}airpipe receive{/} [flags] [dir]
  {b}airpipe update{/} [flags]
  {b}airpipe version{/}
  {b}airpipe help{/} [command]
`

const globalFlagsText = `Flags for every command
  {b}--relay{/} <url>   Use this relay (default ` + defaultRelay + `,
                  or the value of AIRPIPE_RELAY)
  {b}--quiet{/}         Print only results (stdout) and errors (stderr)
  {b}--verbose{/}       After a failure, also print the underlying error
  {b}-h{/}, {b}--help{/}      Show help for the command
`

const exitCodesText = `Exit codes
  0    done
  1    any other failure
  2    wrong flags or arguments, or a path that does not exist
  3    no transfer found for the passphrase, or nobody joined in time
  4    the relay is unreachable, refused the request, or runs another version
  5    larger than the relay stores, or the relay is full
  6    the other side disconnected before the transfer finished
  130  interrupted (Ctrl+C)
`

var helpTopics = map[string]string{
	"": `{b}airpipe{/} sends files between devices, encrypted end to end.

` + usageText + `
Commands
  {b}send{/}      Encrypt files and share them under a passphrase
            like {b}DUSK PINE ECHO GUST 42{/}
  {b}download{/}  Fetch what someone sent, using the passphrase they gave you
  {b}receive{/}   Show a passphrase and a QR code, then wait for a sender
  {b}update{/}    Replace this binary with the latest release
  {b}version{/}   Print the installed version
  {b}help{/}      Show this text, or the help for one command

` + globalFlagsText + `
Environment
  {b}AIRPIPE_RELAY{/}       Relay address, the same as --relay
  {b}AIRPIPE_MODE{/}        p2p or mailbox: how {b}send{/} delivers, the same as --mode
  {b}AIRPIPE_NO_P2P=1{/}    The same as --no-p2p on every command
  {b}AIRPIPE_PASSPHRASE{/}  The passphrase for {b}download{/}, in place of typing it
  {b}AIRPIPE_STUN{/}        Comma-separated STUN servers (host:port) for the direct
                      connection, or {b}none{/} for local network addresses only
  {b}NO_COLOR{/}            Any value switches colours off

Output
  On a terminal, airpipe draws a QR code, colours and a progress bar. The
  QR code needs a window of about 47 columns and 30 rows; in a smaller one
  the link is printed in its place. When
  a stream is not a terminal (a pipe, a file, TERM=dumb) it prints plain
  lines instead: status on stderr, one line per step, and results on
  stdout. {b}send{/} prints "airpipe download <PHRASE>" and the link there;
  {b}download{/} and {b}receive{/} print one path per saved file.

` + exitCodesText + `
Examples
  airpipe send report.pdf
  airpipe send -d photo.jpg notes.txt     {d}# both sides online: files go directly{/}
  airpipe send -m photos/                 {d}# stored on the relay as one zip{/}
  airpipe download DUSK PINE ECHO GUST 42
  airpipe receive ~/Downloads
  airpipe --relay https://my.relay send a.zip

Source      https://github.com/Sanyam-G/Airpipe
Web sender  ` + defaultRelay + `
`,

	"send": `{b}airpipe send{/} [flags] <file or folder>...

Encrypts the files on this machine and shares them under a passphrase like
{b}DUSK PINE ECHO GUST 42{/}. The receiver types the passphrase into
{b}airpipe download{/} or scans the QR code with a phone.

There are two ways to deliver:
  {b}direct{/} (p2p)   Both sides are online now. The files go from this machine to
                 the receiver, with no size limit. Several files travel one
                 after another; a folder travels as one zip.
  {b}mailbox{/}        The encrypted files are stored on the relay and the receiver
                 fetches them later. The relay sets how long it keeps them and
                 the size limit (10 minutes and 500 MB on the default relay).
                 A folder is stored as one zip.

On a terminal, send asks which one to use. When input is not a terminal
(a script, a pipe) and nothing below selects one, it uses mailbox.

Flags
  {b}-d{/}, {b}--direct{/}     Deliver directly (the same as --mode p2p)
  {b}-m{/}, {b}--mailbox{/}    Store on the relay (the same as --mode mailbox)
  {b}--mode{/} <mode>    p2p or mailbox; AIRPIPE_MODE sets the default
  {b}--stay-open{/}      Direct only: after each batch, ask for more files to send
                   over the same connection. The receiver needs --stay-open
                   too. One line per batch; quote a path that contains
                   spaces. An empty line or end of input finishes.
  {b}--no-p2p{/}         Direct only: skip the device-to-device connection and pass
                   the encrypted data through the relay (AIRPIPE_NO_P2P=1)
  {b}--no-qr{/}          Do not draw the QR code
  {b}--link{/}           Also print the link the QR code holds

` + globalFlagsText + `
Examples
  airpipe send report.pdf
  airpipe send -d report.pdf notes.txt
  airpipe send -m photos/
  airpipe send --stay-open -d first.bin
`,

	"download": `{b}airpipe download{/} [flags] [WORD WORD WORD WORD NN] [dir]

Fetches what someone sent under a passphrase and saves it in dir (default:
the current directory). It finds the transfer on its own: files stored on
the relay are downloaded, and a sender that is waiting is connected to.

The passphrase ends with its number; what follows it is the directory.
Upper or lower case, and dashes, underscores or commas between the words,
are all read the same: dusk-pine-echo-gust-42 works. Without a passphrase
on the command line, download reads AIRPIPE_PASSPHRASE, or asks for it on
a terminal, so it need not end up in the shell history.

Flags
  {b}-o{/}, {b}--out{/} <dir>  Save into this directory (it must exist)
  {b}--stay-open{/}   Keep the connection after the first batch and wait for more
                (for a sender that also uses --stay-open)
  {b}--no-p2p{/}      Skip the device-to-device connection and receive through the
                relay (or set AIRPIPE_NO_P2P=1)

` + globalFlagsText + `
Examples
  airpipe download DUSK PINE ECHO GUST 42
  airpipe download DUSK PINE ECHO GUST 42 ~/Downloads
  airpipe download -o ~/Downloads dusk-pine-echo-gust-42
`,

	"receive": `{b}airpipe receive{/} [flags] [dir]

Shows a passphrase and a QR code, then waits for someone to send to this
machine. The sender opens the link, or types the passphrase on the relay's
web page. Files are saved in dir (default: the current directory).

Flags
  {b}-o{/}, {b}--out{/} <dir>  Save into this directory (it must exist)
  {b}--stay-open{/}   Keep waiting for more batches after the first (Ctrl+C to stop)
  {b}--no-p2p{/}      Skip the device-to-device connection and receive through the
                relay (or set AIRPIPE_NO_P2P=1)
  {b}--no-qr{/}       Do not draw the QR code
  {b}--link{/}        Also print the link the QR code holds

` + globalFlagsText + `
Examples
  airpipe receive
  airpipe receive ~/Downloads
`,

	"update": `{b}airpipe update{/} [flags]

Downloads the latest release for this system, checks it against the
checksum GitHub records for it, and replaces this binary in one step. It
prints the installed version, the new one and the link to the release notes.

Nothing is changed when this binary is already the latest release or is
newer than it, or when it was installed with Homebrew (update it with
brew upgrade airpipe).

Flags
  --check          Print whether a newer release exists and change nothing
  --force          Install the latest release even when this binary is newer

` + globalFlagsText,

	"version": `{b}airpipe version{/}

Prints the installed version and the system it was built for.
`,

	"help": `{b}airpipe help{/} [command]

Shows the overview, or the help for one command.
`,
}

// render applies or removes the style marks for one stream.
func (c *cli) render(p palette, text string) string {
	return strings.NewReplacer("{b}", p.bold, "{d}", p.dim, "{/}", p.reset).Replace(text)
}

func (c *cli) printHelp(topic string) {
	fmt.Fprint(c.out, c.render(c.o, helpTopics[topic]))
}
