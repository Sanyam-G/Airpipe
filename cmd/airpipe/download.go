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

func cmdDownload(ctx context.Context, relay string, args []string) error {
	stayOpen, noP2P, args := parseReceiveFlags(args)
	p2pOpts, err := p2pOptions(noP2P)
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
	info, err := checkRelay(ctx, relay)
	if err != nil {
		return err
	}
	secrets := <-derived
	derivedToken := secrets.Token
	derivedKey := secrets.Key

	banner("download")
	fmt.Printf("  Passphrase: %s%s%s\n", colorBrand, passphrase.Normalize(phrase), colorReset)
	fmt.Printf("  Destination: %s%s%s\n", colorBold, destDir, colorReset)
	if stayOpen {
		fmt.Printf("  %sStay-open:%s will wait for more batches if the sender uses a live session.\n", colorDim, colorReset)
	}
	fmt.Println()
	fmt.Print("  Looking up...")

	httpRelay := toHTTP(relay)
	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, httpRelay+"/raw/"+derivedToken, nil)
	if err != nil {
		return err
	}
	resp, err := quickHTTP.Do(headReq)
	if err != nil {
		return fmt.Errorf("relay unreachable: %w", err)
	}
	resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// nothing in the mailbox, try the P2P room
		fmt.Printf("\r  %sNo mailbox transfer; opening direct connection...%s\n\n", colorDim, colorReset)
		wsRelay := toWS(relay)
		receiver := transfer.NewReceiver(wsRelay, derivedToken, derivedKey[:])
		receiver.SetContext(ctx)
		receiver.P2POptions = p2pOpts
		if err := receiver.ConnectLive(); err != nil {
			return fmt.Errorf("no transfer found for that passphrase. Either the link expired, the sender gave up, or the passphrase is wrong")
		}
		defer receiver.Close()

		if stayOpen {
			err := receiver.ReceiveBatches(destDir, func(batchIdx int, paths []string) error {
				if batchIdx > 0 {
					fmt.Printf("\n  %s--- batch %d ---%s\n", colorDim, batchIdx+1, colorReset)
				}
				for _, savedPath := range paths {
					fmt.Printf("\n  %s✓ Saved: %s%s\n", colorGreen, savedPath, colorReset)
				}
				return nil
			}, func(_ int, received, total int64) {
				progress(received, total)
			})
			if err != nil {
				return fmt.Errorf("p2p receive: %w", err)
			}
			fmt.Println()
			return nil
		}

		savedPaths, err := receiver.ReceiveFiles(destDir, func(_ int, received, total int64) {
			progress(received, total)
		})
		if err != nil {
			return fmt.Errorf("p2p receive: %w", err)
		}
		for _, savedPath := range savedPaths {
			fmt.Printf("\n  %s✓ Saved: %s%s\n", colorGreen, savedPath, colorReset)
		}
		fmt.Println()
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server error: %d", resp.StatusCode)
	}

	// pull the ciphertext blob
	fmt.Print("\r  Fetching...   ")
	ciphertext, err := fetchMailbox(ctx, httpRelay, derivedToken, info)
	if err != nil {
		fmt.Println()
		return err
	}
	fmt.Printf("\r  Fetched %s✓%s  %s(%s)%s\n", colorGreen, colorReset, colorDim, fmtBytes(int64(len(ciphertext))), colorReset)

	fmt.Print("  Decrypting...")
	plaintext, err := crypto.Decrypt(ciphertext, derivedKey[:])
	if err != nil {
		return fmt.Errorf("decryption failed (wrong passphrase?): %w", err)
	}
	ciphertext = nil // let the collector take it back before the files are written
	fmt.Printf("\r  Decrypted %s✓%s\n", colorGreen, colorReset)

	// Entries are slices of plaintext, written out without another copy.
	entries, err := mailbox.DecodeView(plaintext)
	if err != nil {
		return fmt.Errorf("invalid mailbox payload: %w", err)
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
		fmt.Printf("\n  %s✓ Saved: %s%s\n", colorGreen, savePath, colorReset)
	}
	fmt.Println()
	return nil
}
