package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/qr"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

// receiveFlags are the flags receive and download share.
type receiveFlags struct {
	stayOpen bool
	noP2P    bool
}

func (c *cli) receiveFlagSet(name string) (*receiveFlags, func(args []string) ([]string, error)) {
	fs := c.flagSet(name)
	var f receiveFlags
	fs.BoolVar(&f.stayOpen, "stay-open", false, "")
	fs.BoolVar(&f.noP2P, "no-p2p", false, "")
	return &f, func(args []string) ([]string, error) { return c.parse(fs, args) }
}

func (c *cli) cmdReceive(ctx context.Context, args []string) error {
	flags, parse := c.receiveFlagSet("receive")
	rest, err := parse(args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return usagef("receive", "receive takes one directory, got %d arguments", len(rest))
	}
	destDir := "."
	if len(rest) == 1 {
		destDir = rest[0]
	}
	relay, err := c.relayURL()
	if err != nil {
		return err
	}
	p2pOpts, err := c.p2pOptions(flags.noP2P)
	if err != nil {
		return err
	}
	info, err := c.checkRelay(ctx, relay)
	if err != nil {
		return err
	}
	wait := info.maxWait()
	phrase := passphrase.Generate()
	secrets := passphrase.Derive(phrase)
	token := secrets.ReceiveToken
	key := secrets.Key[:]

	wsRelay := toWS(relay)
	httpRelay := toHTTP(relay)
	url := fmt.Sprintf("%s/u/%s#%s", httpRelay, token, crypto.KeyToBase64(key))

	o := c.o
	c.banner("receive")
	fmt.Fprintf(c.out, "  Destination: %s%s%s\n\n", o.bold, destDir, o.reset)
	if flags.stayOpen {
		fmt.Fprintf(c.out, "  %sStay-open:%s waiting for multiple batches on this link (Ctrl+C to stop).\n\n", o.dim, o.reset)
	}
	c.passphraseBox(phrase)
	fmt.Fprintf(c.out, "  Tell the sender: type this at %s%s%s\n\n", o.bold, httpRelay, o.reset)
	qr.GenerateTerminal(c.out, url)
	fmt.Fprintf(c.out, "\n  %s%s%s\n\n  %sWaiting for sender (up to %s)...%s\n\n", o.brand, url, o.reset, o.dim, durationText(wait), o.reset)

	receiver := transfer.NewReceiver(wsRelay, token, key)
	receiver.SetContext(ctx)
	receiver.P2POptions = p2pOpts
	receiver.WaitTimeout = wait
	if err := receiver.Connect(); err != nil {
		if errors.Is(err, transfer.ErrNobodyJoined) {
			return nobodyJoined(wait)
		}
		return err
	}
	defer receiver.Close()
	return c.receiveInto(receiver, destDir, flags.stayOpen)
}

// receiveInto saves what a connected receiver is sent and prints each file.
func (c *cli) receiveInto(receiver *transfer.Receiver, destDir string, stayOpen bool) error {
	o := c.o
	saved := func(paths []string) {
		for _, path := range paths {
			fmt.Fprintf(c.out, "\n  %s✓ Saved: %s%s\n", o.green, path, o.reset)
		}
	}
	onProgress := func(_ int, received, total int64) { c.progress(received, total) }

	if stayOpen {
		err := receiver.ReceiveBatches(destDir, func(batchIdx int, paths []string) error {
			if batchIdx > 0 {
				fmt.Fprintf(c.out, "\n  %s--- batch %d ---%s\n", o.dim, batchIdx+1, o.reset)
			}
			saved(paths)
			return nil
		}, onProgress)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out)
		return nil
	}

	paths, err := receiver.ReceiveFiles(destDir, onProgress)
	if err != nil {
		return err
	}
	saved(paths)
	fmt.Fprintln(c.out)
	return nil
}
