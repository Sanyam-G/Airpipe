package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/mailbox"
	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

func (c *cli) cmdDownload(ctx context.Context, args []string) error {
	flags, parse := c.receiveFlagSet("download")
	args, err := parse(args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return usagef("download", "give the passphrase, for example: airpipe download DUSK PINE ECHO GUST 42")
	}
	relay, err := c.relayURL()
	if err != nil {
		return err
	}
	p2pOpts, err := c.p2pOptions(flags.noP2P)
	if err != nil {
		return err
	}
	// The last arg may be a destination dir rather than part of the passphrase.
	destDir := "."
	phraseArgs := args

	if len(args) > 1 {
		last := args[len(args)-1]
		if info, err := os.Stat(last); err == nil && info.IsDir() {
			destDir = last
			phraseArgs = args[:len(args)-1]
		}
	}

	// Key derivation takes about as long as the relay check; run both at once.
	phrase := strings.Join(phraseArgs, " ")
	derived := make(chan passphrase.Secrets, 1)
	go func() { derived <- passphrase.Derive(phrase) }()
	info, err := c.checkRelay(ctx, relay)
	if err != nil {
		return err
	}
	secrets := <-derived
	derivedToken := secrets.Token
	derivedKey := secrets.Key

	o := c.o
	c.banner("download")
	fmt.Fprintf(c.out, "  Passphrase: %s%s%s\n", o.brand, passphrase.Normalize(phrase), o.reset)
	fmt.Fprintf(c.out, "  Destination: %s%s%s\n", o.bold, destDir, o.reset)
	if flags.stayOpen {
		fmt.Fprintf(c.out, "  %sStay-open:%s will wait for more batches if the sender uses a live session.\n", o.dim, o.reset)
	}
	fmt.Fprintln(c.out)
	fmt.Fprint(c.out, "  Looking up...")

	httpRelay := toHTTP(relay)
	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, httpRelay+"/raw/"+derivedToken, nil)
	if err != nil {
		return err
	}
	resp, err := quickHTTP.Do(headReq)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return unreachable(relay, err)
	}
	resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// nothing in the mailbox, try the P2P room
		fmt.Fprintf(c.out, "\r  %sNo mailbox transfer; opening direct connection...%s\n\n", o.dim, o.reset)
		receiver := transfer.NewReceiver(toWS(relay), derivedToken, derivedKey[:])
		receiver.SetContext(ctx)
		receiver.P2POptions = p2pOpts
		if err := receiver.ConnectLive(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return notFound(info, err)
		}
		defer receiver.Close()
		return c.receiveInto(receiver, destDir, flags.stayOpen)
	}
	if resp.StatusCode != http.StatusOK {
		return failf(exitRelay, nil, "The relay answered HTTP %d to the lookup. Try again in a minute.", resp.StatusCode)
	}

	// pull the ciphertext blob
	fmt.Fprint(c.out, "\r  Fetching...   ")
	ciphertext, err := fetchMailbox(ctx, httpRelay, derivedToken, info)
	if err != nil {
		fmt.Fprintln(c.out)
		return err
	}
	fmt.Fprintf(c.out, "\r  Fetched %s✓%s  %s(%s)%s\n", o.green, o.reset, o.dim, fmtBytes(int64(len(ciphertext))), o.reset)

	fmt.Fprint(c.out, "  Decrypting...")
	plaintext, err := crypto.Decrypt(ciphertext, derivedKey[:])
	if err != nil {
		return failf(exitError, err, "The transfer did not decrypt: what the relay holds is damaged or was changed. Ask the sender to send again.")
	}
	ciphertext = nil // let the collector take it back before the files are written
	fmt.Fprintf(c.out, "\r  Decrypted %s✓%s\n", o.green, o.reset)

	// Entries are slices of plaintext, written out without another copy.
	entries, err := mailbox.DecodeView(plaintext)
	if err != nil {
		return failf(exitError, err, "The transfer decrypted but is not in a layout this version reads. Update with: airpipe update.")
	}
	for _, ent := range entries {
		safe, err := transfer.SafeFilename(ent.Name)
		if err != nil {
			return fmt.Errorf("unsafe filename in mailbox: %w", err)
		}
		savePath, err := transfer.SaveFile(destDir, safe, ent.Content)
		if err != nil {
			return fmt.Errorf("save failed: %w", err)
		}
		fmt.Fprintf(c.out, "\n  %s✓ Saved: %s%s\n", o.green, savePath, o.reset)
	}
	fmt.Fprintln(c.out)
	return nil
}

// notFound is the error for a passphrase that leads to no transfer.
func notFound(info relayInfo, cause error) error {
	return failf(exitNotFound, cause, "No transfer found for that passphrase. It may have expired (stored files last %s), the sender may have closed, or a word is mistyped.", info.expiryText())
}
