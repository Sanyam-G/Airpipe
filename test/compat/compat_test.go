package compat

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/Sanyam-G/Airpipe/v5/test/harness"
)

// A change of the protocol version cuts off every released client, so it
// has to be made in two places on purpose: the constant and this file.
func TestProtocolVersionIsTheRecordedOne(t *testing.T) {
	raw, err := os.ReadFile("testdata/protocol_version")
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if int(transfer.ProtocolVersion) != recorded {
		t.Fatalf("transfer.ProtocolVersion is %d and testdata/protocol_version says %d. "+
			"Released clients stop working with a relay or a peer on another version; "+
			"if that is intended, change the file in the same commit.", transfer.ProtocolVersion, recorded)
	}
}

// Thirteen transfers between the released CLI (old) and the working tree
// (new), on a relay from the working tree and on a released relay.
func TestReleasedAndNewInterwork(t *testing.T) {
	oldCLI, oldRelay := os.Getenv("AIRPIPE_COMPAT_CLI"), os.Getenv("AIRPIPE_COMPAT_RELAY")
	if oldCLI == "" || oldRelay == "" {
		t.Skip("set AIRPIPE_COMPAT_CLI and AIRPIPE_COMPAT_RELAY to released binaries to run the transfers")
	}
	bin := t.TempDir()
	newCLI := harness.Build(t, bin, "airpipe")
	newRelay := harness.Build(t, bin, "relay")
	file := harness.RandomFile(t, t.TempDir(), "compat.bin", 5<<20)
	noP2P := []string{"--no-p2p"}

	type side struct {
		name string
		bin  string
	}
	oldSide, newSide := side{"old", oldCLI}, side{"new", newCLI}

	for _, relay := range []struct {
		name  string
		bin   string
		cases []struct {
			send, recv         side
			mode               string
			sendFlags, rcFlags []string
			transport          string
		}
	}{
		{"new relay", newRelay, []struct {
			send, recv         side
			mode               string
			sendFlags, rcFlags []string
			transport          string
		}{
			{oldSide, newSide, "p2p", nil, nil, "p2p"},
			{oldSide, newSide, "p2p", nil, noP2P, "ws"},
			{oldSide, newSide, "mailbox", nil, nil, ""},
			{newSide, oldSide, "p2p", nil, nil, "p2p"},
			{newSide, oldSide, "p2p", noP2P, nil, "ws"},
			{newSide, oldSide, "mailbox", nil, nil, ""},
			{oldSide, oldSide, "p2p", nil, nil, "p2p"},
			{oldSide, oldSide, "mailbox", nil, nil, ""},
		}},
		{"old relay", oldRelay, []struct {
			send, recv         side
			mode               string
			sendFlags, rcFlags []string
			transport          string
		}{
			{newSide, newSide, "p2p", nil, nil, "p2p"},
			{newSide, newSide, "p2p", noP2P, nil, "ws"},
			{newSide, newSide, "mailbox", nil, nil, ""},
			{newSide, oldSide, "p2p", nil, nil, "p2p"},
			{oldSide, newSide, "p2p", nil, nil, "p2p"},
		}},
	} {
		url := harness.StartRelay(t, relay.bin)
		for _, c := range relay.cases {
			name := relay.name + ": " + c.send.name + " send to " + c.recv.name + " download, " + c.mode
			if c.transport == "ws" {
				name += " through the relay"
			}
			t.Run(name, func(t *testing.T) {
				dest := harness.Transfer{
					RelayURL: url, SenderBin: c.send.bin, ReceiverBin: c.recv.bin, Mode: c.mode,
					SenderFlags: c.sendFlags, ReceiverFlags: c.rcFlags,
					// Old clients do not read AIRPIPE_STUN; on loopback the
					// direct connection is made from host addresses anyway.
					Files: []string{file}, WantTransport: c.transport,
				}.Do(t)
				harness.SameFiles(t, dest, file)
			})
		}
	}
}
