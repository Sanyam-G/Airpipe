package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/archive"
	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/mailbox"
	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

func cmdSend(ctx context.Context, relay string, args []string) error {
	sendFS := flag.NewFlagSet("send", flag.ContinueOnError)
	mode := sendFS.String("mode", "", "p2p | mailbox (default: prompt)")
	stayOpen := sendFS.Bool("stay-open", false, "after each p2p batch, prompt for more files (requires receiver --stay-open)")
	noP2P := sendFS.Bool("no-p2p", false, "skip the direct connection and send through the relay (or set AIRPIPE_NO_P2P=1)")
	if err := sendFS.Parse(args); err != nil {
		return err
	}
	files := sendFS.Args()
	if len(files) == 0 {
		return fmt.Errorf("usage: airpipe send [--stay-open] [--no-p2p] [--mode p2p|mailbox] <file> [file2...]")
	}
	p2pOpts, err := p2pOptions(*noP2P)
	if err != nil {
		return err
	}

	anyDir := false
	sizes := make([]int64, len(files))
	for i, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return fmt.Errorf("not found: %s", f)
		}
		if info.IsDir() {
			anyDir = true
		}
		sizes[i] = info.Size()
	}

	// Key derivation takes about as long as the relay check; run both at once.
	phrase := passphrase.Generate()
	derived := make(chan passphrase.Secrets, 1)
	go func() { derived <- passphrase.Derive(phrase) }()

	info, err := checkRelay(ctx, relay)
	if err != nil {
		return err
	}
	resolvedMode, err := resolveMode(ctx, *mode, info)
	if err != nil {
		return err
	}
	if *stayOpen && resolvedMode != "p2p" {
		return fmt.Errorf("--stay-open is only supported in p2p mode (--mode p2p)")
	}

	// More loose files than one bundle holds travel as a zip.
	mailboxMultiNative := resolvedMode == "mailbox" && !anyDir && len(files) > 1 && len(files) <= mailbox.MaxFilesPerSend
	needsZip := anyDir || (len(files) > 1 && !mailboxMultiNative)

	// Mailbox uploads have a size cap: check it before reading anything.
	var mailboxItems []mailbox.File
	if resolvedMode == "mailbox" && !needsZip {
		var total int64
		for i, f := range files {
			mailboxItems = append(mailboxItems, mailbox.File{Name: filepath.Base(f), Size: sizes[i]})
			total += sizes[i]
		}
		what := filepath.Base(files[0])
		if len(files) > 1 {
			what = fmt.Sprintf("these %d files", len(files))
		}
		if err := checkMailboxFits(what, mailboxItems, mailboxMultiNative, total, info); err != nil {
			return err
		}
	}

	var uploadPath, filename string
	var p2pNative []string
	// The temporary zip goes as soon as it has been sent, not when the
	// command ends: with --stay-open the command can stay for a long time.
	removeZip := func() {}
	defer func() { removeZip() }()

	if resolvedMode == "p2p" && !anyDir {
		p2pNative = files
		banner("send")
		for i, f := range files {
			fmt.Printf("  %s%s%s  %s%s%s\n", colorBold, filepath.Base(f), colorReset, colorDim, fmtBytes(sizes[i]), colorReset)
		}
		if len(files) > 1 {
			fmt.Println()
		}
	} else if mailboxMultiNative {
		banner("send")
		for i, f := range files {
			fmt.Printf("  %s%s%s  %s%s%s\n", colorBold, filepath.Base(f), colorReset, colorDim, fmtBytes(sizes[i]), colorReset)
		}
		fmt.Printf("\n  %smailbox%s packing %d files…\n\n", colorDim, colorReset, len(files))
	} else if needsZip {
		banner("send")
		fmt.Printf("  Zipping %d items...", len(files))
		zipPath, err := archive.ZipPathsContext(ctx, files)
		if err != nil {
			return fmt.Errorf("zip failed: %w", err)
		}
		var once sync.Once
		removeZip = func() { once.Do(func() { os.Remove(zipPath) }) }
		uploadPath = zipPath
		filename = archiveName(files)
		stat, err := os.Stat(zipPath)
		if err != nil {
			return fmt.Errorf("zip failed: %w", err)
		}
		fmt.Printf("\r  Zipped %d items %s✓%s  %s(%s → %s)%s\n", len(files), colorGreen, colorReset, colorDim, filename, fmtBytes(stat.Size()), colorReset)
		if resolvedMode == "mailbox" {
			mailboxItems = []mailbox.File{{Name: filename, Size: stat.Size()}}
			if err := checkMailboxFits(filename, mailboxItems, false, stat.Size(), info); err != nil {
				return err
			}
		}
	} else {
		uploadPath = files[0]
		filename = filepath.Base(files[0])
		banner("send")
		fmt.Printf("  %s%s%s  %s%s%s\n", colorBold, filename, colorReset, colorDim, fmtBytes(sizes[0]), colorReset)
	}

	secrets := <-derived
	derivedToken := secrets.Token
	derivedKey := secrets.Key[:]

	httpRelay := toHTTP(relay)
	wsRelay := toWS(relay)

	switch resolvedMode {
	case "p2p":
		items := []transfer.Item{{Path: uploadPath, Name: filename}}
		if p2pNative != nil {
			items = transfer.ItemsFromPaths(p2pNative)
		}
		return sendP2P(ctx, wsRelay, httpRelay, items, removeZip, phrase, derivedToken, derivedKey, *stayOpen, p2pOpts, info.maxWait())
	case "mailbox":
		paths := files
		if !mailboxMultiNative {
			paths = []string{uploadPath}
		}
		return sendMailbox(ctx, httpRelay, paths, mailboxItems, mailboxMultiNative, phrase, derivedToken, derivedKey, info)
	}
	return fmt.Errorf("invalid mode: %s", resolvedMode)
}

// archiveName: a single folder keeps its name, anything else gets an item count.
func archiveName(paths []string) string {
	if len(paths) == 1 {
		return archive.TopName(paths[0]) + ".zip"
	}
	return fmt.Sprintf("airpipe-%d-items.zip", len(paths))
}

func resolveMode(ctx context.Context, flagVal string, info relayInfo) (string, error) {
	if flagVal == "p2p" || flagVal == "mailbox" {
		return flagVal, nil
	}
	if flagVal != "" {
		return "", fmt.Errorf("invalid --mode %q (use p2p or mailbox)", flagVal)
	}
	stat, _ := os.Stdin.Stat()
	if stat.Mode()&os.ModeCharDevice == 0 {
		return "mailbox", nil
	}
	fmt.Printf("\n  Mode?\n")
	fmt.Printf("    %s[1]%s Direct    Both online now, file goes peer-to-peer\n", colorBrand, colorReset)
	fmt.Printf("    %s[2]%s Mailbox   Relay holds it %s (up to %s), receiver picks up later\n", colorBrand, colorReset, info.expiryText(), fmtLimit(info.uploadLimit()))
	fmt.Printf("  Choose %s[1]%s: ", colorBrand, colorReset)
	line, _ := readLine(ctx)
	fmt.Println()
	switch strings.TrimSpace(line) {
	case "", "1":
		return "p2p", nil
	case "2":
		return "mailbox", nil
	}
	return "", fmt.Errorf("invalid choice: %s", line)
}

// sendMailbox encrypts the files and stores them on the relay. Two copies of
// the data are held: the plaintext layout, read from disk straight into
// place, and the sealed output.
func sendMailbox(ctx context.Context, httpRelay string, paths []string, items []mailbox.File, bundle bool, phrase, derivedToken string, derivedKey []byte, info relayInfo) error {
	if len(paths) == 0 || len(paths) != len(items) {
		return fmt.Errorf("nothing to send")
	}
	fmt.Print("  Encrypting...")
	plaintext, err := mailbox.Pack(items, bundle, func(i int, dst []byte) error {
		return readExactly(paths[i], dst)
	})
	if err != nil {
		return err
	}
	ciphertext, err := crypto.Encrypt(plaintext, derivedKey)
	if err != nil {
		return fmt.Errorf("encryption failed: %w", err)
	}
	plaintext = nil // let the collector take it back before the upload

	fmt.Printf("\r  Encrypted %s✓%s\n", colorGreen, colorReset)
	fmt.Print("  Uploading...\n\n")

	token, err := uploadEncrypted(ctx, httpRelay, ciphertext, derivedToken, info)
	if err != nil {
		return err
	}

	displayPassphrase(phrase, httpRelay, token, derivedKey)
	fmt.Printf("  %sE2E encrypted. Expires in %s.%s\n\n", colorDim, info.expiryText(), colorReset)
	return nil
}

// readExactly fills dst from the file at path and fails when the file is not
// exactly that long any more (it changed after its size was taken).
func readExactly(path string, dst []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read failed: %w", err)
	}
	defer f.Close()
	if _, err := io.ReadFull(f, dst); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("%s changed while it was being read", filepath.Base(path))
		}
		return fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	var one [1]byte
	if n, _ := f.Read(one[:]); n != 0 {
		return fmt.Errorf("%s changed while it was being read", filepath.Base(path))
	}
	return nil
}

func sendP2P(ctx context.Context, wsRelay, httpRelay string, items []transfer.Item, afterFirstBatch func(), phrase, derivedToken string, derivedKey []byte, stayOpen bool, p2pOpts transfer.P2POptions, wait time.Duration) error {
	if len(items) == 0 {
		return fmt.Errorf("nothing to send")
	}
	displayPassphrase(phrase, httpRelay, derivedToken, derivedKey)
	fmt.Printf("  %sWaiting for receiver to join (up to %s)...%s\n\n", colorDim, durationText(wait), colorReset)

	sender := transfer.NewSender(wsRelay, derivedToken, derivedKey)
	sender.SetContext(ctx)
	sender.P2POptions = p2pOpts
	if err := sender.ConnectLive(); err != nil {
		return fmt.Errorf("connect to relay: %w", err)
	}
	defer sender.Close()

	if err := sender.WaitForPeer(wait); err != nil {
		if errors.Is(err, transfer.ErrNobodyJoined) {
			return nobodyJoined(wait)
		}
		return fmt.Errorf("waiting for receiver: %w", err)
	}
	fmt.Printf("  %s✓ Receiver joined%s\n", colorGreen, colorReset)

	progressBatch := func(batch []transfer.Item) func(fileIdx int, sent, total int64) {
		return func(fileIdx int, sent, total int64) {
			if len(batch) > 1 {
				fmt.Fprintf(os.Stderr, "\n  [%d/%d] %s ", fileIdx+1, len(batch), batch[fileIdx].DisplayName())
			}
			progress(sent, total)
		}
	}

	sendAndSummarize := func(batch []transfer.Item) error {
		// Sizes are read before sending: a temporary zip is gone afterwards.
		sizes := make([]int64, len(batch))
		for i, it := range batch {
			if st, err := os.Stat(it.Path); err == nil {
				sizes[i] = st.Size()
			}
		}
		send := sender.SendItems
		if stayOpen {
			send = sender.SendItemBatch
		}
		if err := send(batch, progressBatch(batch)); err != nil {
			return fmt.Errorf("send file: %w", err)
		}
		fmt.Fprintf(os.Stderr, "\r%s\n", strings.Repeat(" ", 80))
		printSentBatchSummary(batch, sizes)
		return nil
	}

	batch := items
	first := true
	for {
		err := sendAndSummarize(batch)
		if first && afterFirstBatch != nil {
			afterFirstBatch()
		}
		first = false
		if err != nil {
			return err
		}
		if !stayOpen {
			break
		}
		next, err := readNextSendPaths(ctx)
		if err != nil {
			return err
		}
		if len(next) == 0 {
			break
		}
		batch = transfer.ItemsFromPaths(next)
	}
	fmt.Println()
	return nil
}

func printSentBatchSummary(items []transfer.Item, sizes []int64) {
	if len(items) == 1 {
		fmt.Printf("\r  %s✓ Sent %s%s  %s(%s)%s\n", colorGreen, colorReset, items[0].DisplayName(), colorDim, fmtBytes(sizes[0]), colorReset)
		return
	}
	fmt.Printf("  %s✓ Sent %d files%s\n", colorGreen, len(items), colorReset)
	for i, it := range items {
		fmt.Printf("    %s%s%s  %s%s%s\n", colorBold, it.DisplayName(), colorReset, colorDim, fmtBytes(sizes[i]), colorReset)
	}
}

func readNextSendPaths(ctx context.Context) ([]string, error) {
	fmt.Fprintf(os.Stderr, "\n  %sMore files? Enter paths (space-separated), or press Enter to finish:%s ", colorDim, colorReset)
	line, err := readLine(ctx)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return nil, nil
	}
	var out []string
	for _, p := range fields {
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("not found: %s", p)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("folders must be zipped for p2p; choose files only, or start a new send: %s", p)
		}
		out = append(out, p)
	}
	return out, nil
}
