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
	if name == "receive" {
		fs.BoolVar(&c.noQR, "no-qr", false, "")
	}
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

	c.banner("receive")
	if c.screen() {
		o := c.o
		fmt.Fprintf(c.out, "  Destination: %s%s%s\n\n", o.bold, destDir, o.reset)
		c.passphraseBox(phrase)
		fmt.Fprintf(c.out, "  Tell the sender: type this at %s%s%s\n", o.bold, httpRelay, o.reset)
		if !c.noQR {
			qr.GenerateTerminal(c.out, url)
		}
		fmt.Fprintf(c.out, "\n  %s%s%s\n\n", o.brand, url, o.reset)
	} else {
		// For a script: the passphrase, then the link, then one path per
		// saved file.
		fmt.Fprintf(c.out, "%s\n%s\n", phrase, url)
	}
	if flags.stayOpen {
		c.say("Waiting for the sender (up to %s); more batches are accepted until Ctrl+C...", durationText(wait))
	} else {
		c.say("Waiting for the sender (up to %s)...", durationText(wait))
	}

	receiver := transfer.NewReceiver(wsRelay, token, key)
	receiver.SetContext(ctx)
	receiver.P2POptions = p2pOpts
	receiver.WaitTimeout = wait
	if err := receiver.Connect(); err != nil {
		if errors.Is(err, transfer.ErrNobodyJoined) {
			return nobodyJoined(wait)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return unreachable(httpRelay, err)
	}
	defer receiver.Close()
	c.ok("Sender joined")
	return c.receiveInto(receiver, destDir, flags.stayOpen)
}

// receiveInto saves what a connected receiver is sent and prints each file.
func (c *cli) receiveInto(receiver *transfer.Receiver, destDir string, stayOpen bool) error {
	receiver.OnEvent = c.transportEvent("receiving")
	onProgress := func(_ int, received, total int64) { c.progress("", false, received, total) }

	if stayOpen {
		err := receiver.ReceiveBatches(destDir, func(_ int, paths []string) error {
			for _, path := range paths {
				c.saved(path)
			}
			return nil
		}, onProgress)
		if err != nil {
			return err
		}
		c.gap()
		return nil
	}

	paths, err := receiver.ReceiveFiles(destDir, onProgress)
	if err != nil {
		return err
	}
	for _, path := range paths {
		c.saved(path)
	}
	c.gap()
	return nil
}
