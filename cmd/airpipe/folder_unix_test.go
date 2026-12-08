//go:build !windows

package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

var phraseLine = regexp.MustCompile(`airpipe download ([A-Z]+ [A-Z]+ [A-Z]+ [A-Z]+ [0-9]{2})`)

func (p *cliProcess) phrase(t *testing.T) []string {
	t.Helper()
	p.waitForOutput(t, "airpipe download ")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m := phraseLine.FindStringSubmatch(p.out.String()); m != nil {
			return strings.Fields(m[1])
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no passphrase in the output:\n%s", p.out.String())
	return nil
}

// stacks asks a process that is still running for its goroutine stacks
// (SIGQUIT) and returns everything it printed, so a stalled transfer in a
// test log shows where each side was waiting.
func (p *cliProcess) stacks() string {
	select {
	case <-p.exited:
	default:
		p.cmd.Process.Signal(syscall.SIGQUIT)
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
		}
	}
	return p.out.String()
}

func (p *cliProcess) waitExit(t *testing.T) int {
	t.Helper()
	select {
	case <-p.exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("still running after 30 s:\n%s", p.stacks())
	}
	return p.cmd.ProcessState.ExitCode()
}

// A folder sent on the live path arrives as <folder>.zip with the files'
// dates, on the direct path and through the relay, and the sender's
// temporary zip is gone once the transfer ended.
func TestFolderOnTheLivePathArrivesUnderItsName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
	}{{"direct", nil}, {"relay", []string{"--no-p2p"}}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startRelay(t)
			folder := filepath.Join(t.TempDir(), "holiday photos")
			when := time.Date(2022, 8, 14, 16, 20, 0, 0, time.UTC)
			for _, name := range []string{"one.txt", filepath.Join("day 2", "two.txt")} {
				path := filepath.Join(folder, name)
				os.MkdirAll(filepath.Dir(path), 0o755)
				os.WriteFile(path, bytes.Repeat([]byte(name+"\n"), 5000), 0o644)
				os.Chtimes(path, when, when)
			}

			args := append([]string{"send", "--mode", "p2p"}, tc.flags...)
			sender := startCLI(t, srv.URL, append(args, folder)...)
			words := sender.phrase(t)
			if zips, _ := filepath.Glob(filepath.Join(sender.tmpDir, "airpipe-*.zip")); len(zips) != 1 {
				t.Fatalf("temporary zips while waiting: %v", zips)
			}

			dest := t.TempDir()
			receiver := startCLI(t, srv.URL, append(append([]string{"download"}, words...), dest)...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("sender output:\n%s", sender.stacks())
				}
			})
			if code := receiver.waitExit(t); code != 0 {
				t.Fatalf("receiver exit %d:\n%s", code, receiver.out.String())
			}
			if code := sender.waitExit(t); code != 0 {
				t.Fatalf("sender exit %d:\n%s", code, sender.out.String())
			}

			if got := filesIn(t, dest); len(got) != 1 || got[0] != "holiday photos.zip" {
				t.Fatalf("received %v, want [holiday photos.zip]", got)
			}
			if !strings.Contains(ansi.ReplaceAllString(sender.out.String(), ""), "Sent holiday photos.zip") {
				t.Errorf("sender did not name the archive:\n%s", sender.out.String())
			}
			if left := filesIn(t, sender.tmpDir); len(left) != 0 {
				t.Errorf("left in the sender's temporary folder: %v", left)
			}

			r, err := zip.OpenReader(filepath.Join(dest, "holiday photos.zip"))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			names := map[string]bool{}
			for _, f := range r.File {
				names[f.Name] = true
				if !f.Modified.Equal(when) {
					t.Errorf("%s modified %s, want %s", f.Name, f.Modified.UTC(), when)
				}
			}
			if !names["holiday photos/one.txt"] || !names["holiday photos/day 2/two.txt"] || len(names) != 2 {
				t.Errorf("entries: %v", names)
			}
		})
	}
}
