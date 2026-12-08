package main

import (
	"context"
	"errors"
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

const (
	modeP2P     = "p2p"
	modeMailbox = "mailbox"
)

const stayOpenNeedsDirect = "--stay-open works only with a direct send (-d); a mailbox send ends after its upload"

func (c *cli) cmdSend(ctx context.Context, args []string) error {
	fs := c.flagSet("send")
	mode := fs.String("mode", "", "")
	var direct, viaMailbox bool
	fs.BoolVar(&direct, "direct", false, "")
	fs.BoolVar(&direct, "d", false, "")
	fs.BoolVar(&viaMailbox, "mailbox", false, "")
	fs.BoolVar(&viaMailbox, "m", false, "")
	stayOpen := fs.Bool("stay-open", false, "")
	noP2P := fs.Bool("no-p2p", false, "")
	files, err := c.parse(fs, args)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return usagef("send", "name at least one file or folder to send")
	}
	chosen, err := c.chosenMode(*mode, direct, viaMailbox)
	if err != nil {
		return err
	}
	if *stayOpen && chosen == modeMailbox {
		return usagef("send", stayOpenNeedsDirect)
	}
	relay, err := c.relayURL()
	if err != nil {
		return err
	}
	p2pOpts, err := c.p2pOptions(*noP2P)
	if err != nil {
		return err
	}

	anyDir := false
	sizes := make([]int64, len(files))
	for i, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return usagef("send", "no such file or folder: %s", f)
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

	info, err := c.checkRelay(ctx, relay)
	if err != nil {
		return err
	}
	resolvedMode, err := c.resolveMode(ctx, chosen, info)
	if err != nil {
		return err
	}
	if *stayOpen && resolvedMode != modeP2P {
		return usagef("send", stayOpenNeedsDirect)
	}

	// More loose files than one bundle holds travel as a zip.
	mailboxMultiNative := resolvedMode == modeMailbox && !anyDir && len(files) > 1 && len(files) <= mailbox.MaxFilesPerSend
	needsZip := anyDir || (len(files) > 1 && !mailboxMultiNative)

	// Mailbox uploads have a size cap: check it before reading anything.
	var mailboxItems []mailbox.File
	if resolvedMode == modeMailbox && !needsZip {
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

	o := c.o
	listFiles := func() {
		for i, f := range files {
			fmt.Fprintf(c.out, "  %s%s%s  %s%s%s\n", o.bold, filepath.Base(f), o.reset, o.dim, fmtBytes(sizes[i]), o.reset)
		}
	}
	c.banner("send")
	switch {
	case resolvedMode == modeP2P && !anyDir:
		p2pNative = files
		listFiles()
		if len(files) > 1 {
			fmt.Fprintln(c.out)
		}
	case mailboxMultiNative:
		listFiles()
		fmt.Fprintf(c.out, "\n  %smailbox%s packing %d files…\n\n", o.dim, o.reset, len(files))
	case needsZip:
		fmt.Fprintf(c.out, "  Zipping %d items...", len(files))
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
		fmt.Fprintf(c.out, "\r  Zipped %d items %s✓%s  %s(%s → %s)%s\n", len(files), o.green, o.reset, o.dim, filename, fmtBytes(stat.Size()), o.reset)
		if resolvedMode == modeMailbox {
			mailboxItems = []mailbox.File{{Name: filename, Size: stat.Size()}}
			if err := checkMailboxFits(filename, mailboxItems, false, stat.Size(), info); err != nil {
				return err
			}
		}
	default:
		uploadPath = files[0]
		filename = filepath.Base(files[0])
		fmt.Fprintf(c.out, "  %s%s%s  %s%s%s\n", o.bold, filename, o.reset, o.dim, fmtBytes(sizes[0]), o.reset)
	}

	secrets := <-derived
	derivedToken := secrets.Token
	derivedKey := secrets.Key[:]

	httpRelay := toHTTP(relay)
	wsRelay := toWS(relay)

	if resolvedMode == modeP2P {
		items := []transfer.Item{{Path: uploadPath, Name: filename}}
		if p2pNative != nil {
			items = transfer.ItemsFromPaths(p2pNative)
		}
		return c.sendP2P(ctx, wsRelay, httpRelay, items, removeZip, phrase, derivedToken, derivedKey, *stayOpen, p2pOpts, info.maxWait())
	}
	paths := files
	if !mailboxMultiNative {
		paths = []string{uploadPath}
	}
	return c.sendMailbox(ctx, httpRelay, paths, mailboxItems, mailboxMultiNative, phrase, derivedToken, derivedKey, info)
}

// archiveName: a single folder keeps its name, anything else gets an item count.
func archiveName(paths []string) string {
	if len(paths) == 1 {
		return archive.TopName(paths[0]) + ".zip"
	}
	return fmt.Sprintf("airpipe-%d-items.zip", len(paths))
}

// parseMode accepts the names a person might use for the two modes.
func parseMode(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "p2p", "direct":
		return modeP2P, true
	case "mailbox":
		return modeMailbox, true
	}
	return "", false
}

// chosenMode is the delivery mode named by the flags or AIRPIPE_MODE, or ""
// when neither names one. It runs before any network call.
func (c *cli) chosenMode(modeFlag string, direct, viaMailbox bool) (string, error) {
	named := 0
	for _, set := range []bool{modeFlag != "", direct, viaMailbox} {
		if set {
			named++
		}
	}
	if named > 1 {
		return "", usagef("send", "use only one of --mode, -d/--direct and -m/--mailbox")
	}
	switch {
	case direct:
		return modeP2P, nil
	case viaMailbox:
		return modeMailbox, nil
	case modeFlag != "":
		mode, ok := parseMode(modeFlag)
		if !ok {
			return "", usagef("send", "--mode is %q; it must be p2p or mailbox", modeFlag)
		}
		return mode, nil
	}
	if v := strings.TrimSpace(c.env("AIRPIPE_MODE")); v != "" {
		mode, ok := parseMode(v)
		if !ok {
			return "", usagef("send", "AIRPIPE_MODE is %q; it must be p2p or mailbox", v)
		}
		return mode, nil
	}
	return "", nil
}

// resolveMode asks which mode to use when nothing named one. Without a
// terminal to ask on, the mode is mailbox: the command can finish without
// anyone on the other side.
func (c *cli) resolveMode(ctx context.Context, chosen string, info relayInfo) (string, error) {
	if chosen != "" {
		return chosen, nil
	}
	if !c.stdinTTY {
		return modeMailbox, nil
	}
	o := c.o
	fmt.Fprintf(c.out, "\n  Mode?\n")
	fmt.Fprintf(c.out, "    %s[1]%s Direct    Both online now, file goes peer-to-peer\n", o.brand, o.reset)
	fmt.Fprintf(c.out, "    %s[2]%s Mailbox   Relay holds it %s (up to %s), receiver picks up later\n", o.brand, o.reset, info.expiryText(), fmtLimit(info.uploadLimit()))
	for {
		fmt.Fprintf(c.out, "  Choose %s[1]%s: ", o.brand, o.reset)
		line, err := c.readLine(ctx)
		fmt.Fprintln(c.out)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "", "1", "d", "direct", "p2p":
			return modeP2P, nil
		case "2", "m", "mailbox":
			return modeMailbox, nil
		}
		if err != nil {
			// End of input after something that is not an answer.
			return "", usagef("send", "no mode chosen; pass -d (direct) or -m (mailbox)")
		}
		fmt.Fprintf(c.out, "  Type 1 for direct or 2 for mailbox.\n")
	}
}

// sendMailbox encrypts the files and stores them on the relay. Two copies of
// the data are held: the plaintext layout, read from disk straight into
// place, and the sealed output.
func (c *cli) sendMailbox(ctx context.Context, httpRelay string, paths []string, items []mailbox.File, bundle bool, phrase, derivedToken string, derivedKey []byte, info relayInfo) error {
	if len(paths) == 0 || len(paths) != len(items) {
		return fmt.Errorf("nothing to send")
	}
	o := c.o
	fmt.Fprint(c.out, "  Encrypting...")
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

	fmt.Fprintf(c.out, "\r  Encrypted %s✓%s\n", o.green, o.reset)
	fmt.Fprint(c.out, "  Uploading...\n\n")

	token, err := c.uploadEncrypted(ctx, httpRelay, ciphertext, derivedToken, info)
	if err != nil {
		return err
	}

	c.displayPassphrase(phrase, httpRelay, token, derivedKey)
	fmt.Fprintf(c.out, "  %sE2E encrypted. Expires in %s.%s\n\n", o.dim, info.expiryText(), o.reset)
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

func (c *cli) sendP2P(ctx context.Context, wsRelay, httpRelay string, items []transfer.Item, afterFirstBatch func(), phrase, derivedToken string, derivedKey []byte, stayOpen bool, p2pOpts transfer.P2POptions, wait time.Duration) error {
	if len(items) == 0 {
		return fmt.Errorf("nothing to send")
	}
	o := c.o
	c.displayPassphrase(phrase, httpRelay, derivedToken, derivedKey)
	fmt.Fprintf(c.out, "  %sWaiting for receiver to join (up to %s)...%s\n\n", o.dim, durationText(wait), o.reset)

	sender := transfer.NewSender(wsRelay, derivedToken, derivedKey)
	sender.SetContext(ctx)
	sender.P2POptions = p2pOpts
	if err := sender.ConnectLive(); err != nil {
		return unreachable(httpRelay, err)
	}
	defer sender.Close()

	if err := sender.WaitForPeer(wait); err != nil {
		if errors.Is(err, transfer.ErrNobodyJoined) {
			return nobodyJoined(wait)
		}
		return failf(exitRelay, err, "The connection to the relay closed while waiting for the receiver. Run the send again.")
	}
	fmt.Fprintf(c.out, "  %s✓ Receiver joined%s\n", o.green, o.reset)

	progressBatch := func(batch []transfer.Item) func(fileIdx int, sent, total int64) {
		return func(fileIdx int, sent, total int64) {
			if len(batch) > 1 {
				fmt.Fprintf(c.errw, "\n  [%d/%d] %s ", fileIdx+1, len(batch), batch[fileIdx].DisplayName())
			}
			c.progress(sent, total)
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
			return err
		}
		fmt.Fprintf(c.errw, "\r%s\n", strings.Repeat(" ", 80))
		c.printSentBatchSummary(batch, sizes)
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
		next, err := c.readNextSendPaths(ctx)
		if err != nil {
			return err
		}
		if len(next) == 0 {
			break
		}
		batch = transfer.ItemsFromPaths(next)
	}
	fmt.Fprintln(c.out)
	return nil
}

func (c *cli) printSentBatchSummary(items []transfer.Item, sizes []int64) {
	o := c.o
	if len(items) == 1 {
		fmt.Fprintf(c.out, "\r  %s✓ Sent %s%s  %s(%s)%s\n", o.green, o.reset, items[0].DisplayName(), o.dim, fmtBytes(sizes[0]), o.reset)
		return
	}
	fmt.Fprintf(c.out, "  %s✓ Sent %d files%s\n", o.green, len(items), o.reset)
	for i, it := range items {
		fmt.Fprintf(c.out, "    %s%s%s  %s%s%s\n", o.bold, it.DisplayName(), o.reset, o.dim, fmtBytes(sizes[i]), o.reset)
	}
}

// readNextSendPaths asks for the next batch of a --stay-open send. An empty
// line or the end of input finishes the session; a line that names something
// that cannot be sent is reported and asked again.
func (c *cli) readNextSendPaths(ctx context.Context) ([]string, error) {
	for {
		fmt.Fprintf(c.errw, "\n  %sMore files? Type the paths and press Enter (quote a path with spaces); an empty line finishes:%s ", c.e.dim, c.e.reset)
		line, err := c.readLine(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		line = strings.TrimSpace(line)
		if line == "" {
			// Also the end of input: there is nothing more to send.
			return nil, nil
		}
		paths, problem := nextSendPaths(line)
		if problem == "" {
			return paths, nil
		}
		fmt.Fprintf(c.errw, "\n  %s%s%s\n", c.e.red, problem, c.e.reset)
		if err != nil {
			return nil, nil
		}
	}
}

// nextSendPaths turns one typed line into the files of a batch, or says in
// problem why it cannot.
func nextSendPaths(line string) (paths []string, problem string) {
	// A line that is one existing path is taken whole, spaces included.
	if _, err := os.Stat(line); err == nil {
		paths = []string{line}
	} else if paths, err = splitPaths(line); err != nil {
		return nil, err.Error()
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, "No such file: " + p
		}
		if info.IsDir() {
			return nil, "A folder cannot be added to an open session; start a new send for " + p
		}
	}
	return paths, ""
}

// splitPaths splits a line the way a shell does: spaces separate paths,
// quotes and backslashes keep a space inside one.
func splitPaths(line string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote rune
	escaped := false
	for _, r := range line {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\\' && filepath.Separator != '\\':
			// Not on Windows, where it separates path elements.
			escaped, inWord = true, true
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("a quote in that line is not closed")
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}
