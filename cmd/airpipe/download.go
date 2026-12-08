package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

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
	phrase, destDir, err := c.phraseAndDest(ctx, args, flags.out)
	if err != nil {
		return err
	}
	relay, err := c.relayURL()
	if err != nil {
		return err
	}
	p2pOpts, err := c.p2pOptions(flags.noP2P)
	if err != nil {
		return err
	}

	// Key derivation takes about as long as the relay check; run both at once.
	derived := make(chan passphrase.Secrets, 1)
	go func() { derived <- passphrase.Derive(phrase) }()
	info, err := c.checkRelay(ctx, relay)
	if err != nil {
		return err
	}
	secrets := <-derived
	derivedToken := secrets.Token
	derivedKey := secrets.Key

	c.banner("download")
	if c.errTTY {
		c.say("Passphrase:  %s", passphrase.Normalize(phrase))
		c.say("Destination: %s", destDir)
	}
	c.busy("Looking up...")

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
		// Nothing is stored under the passphrase. A sender that waits is in
		// the room for it; when the relay says the room is empty there is
		// nothing to wait for.
		waiting, full, known := roomStatus(ctx, httpRelay, derivedToken)
		if full {
			return failf(exitError, nil, roomFullText)
		}
		if known && !waiting {
			return notFound(info, nil)
		}
		c.busy("Connecting to the sender...")
		receiver := transfer.NewReceiver(toWS(relay), derivedToken, derivedKey[:])
		receiver.SetContext(ctx)
		receiver.P2POptions = p2pOpts
		receiver.FirstMessageWait = c.firstMessageWait
		if err := receiver.ConnectLive(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return notFound(info, err)
		}
		defer receiver.Close()
		err := c.receiveInto(receiver, destDir, flags.stayOpen)
		if errors.Is(err, transfer.ErrNoSender) {
			return notFound(info, err)
		}
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return failf(exitRelay, nil, "The relay answered HTTP %d to the lookup. Try again in a minute.", resp.StatusCode)
	}

	c.busy("Fetching...")
	ciphertext, err := c.fetchMailbox(ctx, httpRelay, derivedToken, info)
	if err != nil {
		return err
	}
	c.busy("Decrypting %s...", fmtBytes(int64(len(ciphertext))))
	plaintext, err := crypto.Decrypt(ciphertext, derivedKey[:])
	if err != nil {
		return failf(exitError, err, "The transfer did not decrypt: what the relay holds is damaged or was changed. Ask the sender to send again.")
	}
	ciphertext = nil // let the collector take it back before the files are written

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
		c.saved(savePath)
	}
	c.gap()
	return nil
}

// notFound is the error for a passphrase that leads to no transfer.
func notFound(info relayInfo, cause error) error {
	return failf(exitNotFound, cause, "No transfer found for that passphrase. It may have expired (stored files last %s), the sender may have closed, or a word is mistyped.", info.expiryText())
}

// roomStatus asks the relay about the room for token: one client waiting in
// it, or two already in it (full). known is false when the relay gave no
// usable answer; the caller then joins the room to find out. Relays up to
// v5.1.0 do not report full, so for them a full room reads as not waiting.
func roomStatus(ctx context.Context, httpRelay, token string) (waiting, full, known bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpRelay+"/room/"+token, nil)
	if err != nil {
		return false, false, false
	}
	resp, err := quickHTTP.Do(req)
	if err != nil {
		return false, false, false
	}
	defer resp.Body.Close()
	var status struct {
		Waiting *bool `json:"waiting"`
		Full    bool  `json:"full"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&status) != nil || status.Waiting == nil {
		return false, false, false
	}
	return *status.Waiting, status.Full, true
}
