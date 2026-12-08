package main

import (
	"context"
	"os"
	"strings"
	"unicode"

	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

// A passphrase is used for key derivation exactly as passphrase.Normalize
// leaves it. The helpers here only decide which of the typed arguments are
// the passphrase, and offer the generated form when the typed one differs
// from it in separators alone.

// phraseSeparators are characters people type between the words in place of
// spaces.
const phraseSeparators = "-_,"

// phraseTokens splits what was typed into words, treating the separators as
// spaces.
func phraseTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(phraseSeparators, r)
	})
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isLetters(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

// generatedShape reports whether phrase looks like what send prints: four
// or more words, then a two-digit number.
func generatedShape(phrase string) bool {
	fields := strings.Fields(phrase)
	if len(fields) < 5 || len(fields[len(fields)-1]) != 2 || !isNumber(fields[len(fields)-1]) {
		return false
	}
	for _, w := range fields[:len(fields)-1] {
		if !isLetters(w) {
			return false
		}
	}
	return true
}

// splitPhraseArgs separates the passphrase from what follows it. A
// passphrase ends with its number, so the arguments up to the first one that
// holds a number are the passphrase and the rest is the destination. found
// is false when no argument holds a number.
func splitPhraseArgs(args []string) (phrase string, rest []string, found bool) {
	for i, a := range args {
		for _, tok := range phraseTokens(a) {
			if isNumber(tok) {
				return strings.Join(args[:i+1], " "), args[i+1:], true
			}
		}
	}
	return strings.Join(args, " "), nil, false
}

// repairPhrase returns the passphrase to use for what was typed. When the
// typed form is not in the generated shape but becomes it once the
// separators are read as spaces, that form is returned and changed is true.
// Anything else is returned as typed.
func repairPhrase(typed string) (phrase string, changed bool) {
	normal := passphrase.Normalize(typed)
	if generatedShape(normal) {
		return normal, false
	}
	if repaired := strings.ToUpper(strings.Join(phraseTokens(typed), " ")); generatedShape(repaired) {
		return repaired, true
	}
	return normal, false
}

// phraseNotices says what looks wrong in a passphrase, for a person to
// compare with what they were told. The attempt runs either way.
func phraseNotices(phrase string) []string {
	var notices []string
	fields := strings.Fields(phrase)
	if len(fields) == 0 {
		return nil
	}
	words := fields
	if isNumber(fields[len(fields)-1]) {
		words = fields[:len(fields)-1]
	} else {
		notices = append(notices, "A passphrase ends with a two-digit number, like DUSK PINE ECHO GUST 42.")
	}
	for _, w := range words {
		if isLetters(w) && !passphrase.IsWord(w) {
			notices = append(notices, transfer.Printable(strings.ToUpper(w))+" is not one of the words AirPipe uses; the closest one is "+passphrase.Closest(w)+".")
		}
	}
	return notices
}

// phraseAndDest works out the passphrase and the destination directory of a
// download from the plain arguments, --out, AIRPIPE_PASSPHRASE and, on a
// terminal, a prompt. Nothing is sent anywhere before it returns.
func (c *cli) phraseAndDest(ctx context.Context, args []string, out string) (phrase, destDir string, err error) {
	typed, rest, found := splitPhraseArgs(args)
	switch {
	case found:
	case strings.TrimSpace(c.env("AIRPIPE_PASSPHRASE")) != "":
		// The passphrase comes from the environment; what was typed is the
		// destination.
		typed, rest = c.env("AIRPIPE_PASSPHRASE"), args
	case len(args) == 0:
		if !c.stdinTTY {
			return "", "", usagef("download", "give the passphrase, for example: airpipe download DUSK PINE ECHO GUST 42")
		}
		c.clearStatus()
		c.errPrintf("  Passphrase: ")
		line, _ := c.readLine(ctx)
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if typed = strings.TrimSpace(line); typed == "" {
			return "", "", usagef("download", "no passphrase was entered")
		}
	case len(args) > 1:
		// No number anywhere: an existing directory at the end is still
		// taken as the destination.
		if info, statErr := os.Stat(args[len(args)-1]); statErr == nil && info.IsDir() {
			typed, rest = strings.Join(args[:len(args)-1], " "), args[len(args)-1:]
		}
	}

	switch {
	case len(rest) > 1:
		return "", "", usagef("download", "unexpected arguments after the passphrase and the directory: %s", strings.Join(rest[1:], " "))
	case len(rest) == 1 && out != "":
		return "", "", usagef("download", "the directory is given twice: %s and --out %s", rest[0], out)
	case len(rest) == 1:
		out = rest[0]
	}
	destDir, err = destination("download", out)
	if err != nil {
		return "", "", err
	}

	phrase, changed := repairPhrase(typed)
	if changed {
		c.say("Reading it as: %s", phrase)
	}
	for _, n := range phraseNotices(phrase) {
		c.say("%s", n)
	}
	return phrase, destDir, nil
}

// destination checks the directory files are saved in before anything else
// happens. An empty name means the current directory.
func destination(command, dir string) (string, error) {
	if dir == "" {
		return ".", nil
	}
	info, err := os.Stat(dir)
	switch {
	case err != nil:
		return "", usagef(command, "the directory %s does not exist; create it first or name another one", dir)
	case !info.IsDir():
		return "", usagef(command, "%s is a file, not a directory to save into", dir)
	}
	return dir, nil
}
