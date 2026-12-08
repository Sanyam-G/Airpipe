package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/gorilla/websocket"
)

func TestSplitPhraseArgs(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		phrase string
		rest   []string
		found  bool
	}{
		{[]string{"DUSK", "PINE", "ECHO", "GUST", "42"}, "DUSK PINE ECHO GUST 42", nil, true},
		{[]string{"DUSK", "PINE", "ECHO", "GUST", "42", "downloads"}, "DUSK PINE ECHO GUST 42", []string{"downloads"}, true},
		{[]string{"DUSK PINE ECHO GUST 42", "downloads"}, "DUSK PINE ECHO GUST 42", []string{"downloads"}, true},
		{[]string{"dusk-pine-echo-gust-42"}, "dusk-pine-echo-gust-42", nil, true},
		{[]string{"dusk-pine-echo-gust-42", "42"}, "dusk-pine-echo-gust-42", []string{"42"}, true},
		{[]string{"DUSK", "PINE", "ECHO", "GUST", "42", "42"}, "DUSK PINE ECHO GUST 42", []string{"42"}, true},
		{[]string{"DUSK,PINE", "ECHO_GUST", "42", "a", "b"}, "DUSK,PINE ECHO_GUST 42", []string{"a", "b"}, true},
		// A longer phrase still ends with its number.
		{[]string{"DUSK", "PINE", "ECHO", "GUST", "ACID", "42", "dir"}, "DUSK PINE ECHO GUST ACID 42", []string{"dir"}, true},
		{[]string{"DUSK", "PINE", "ECHO", "GUST"}, "DUSK PINE ECHO GUST", nil, false},
		{nil, "", nil, false},
	} {
		phrase, rest, found := splitPhraseArgs(tc.args)
		if phrase != tc.phrase || !slices.Equal(rest, tc.rest) || found != tc.found {
			t.Errorf("%q: phrase %q rest %q found %v; want %q %q %v", tc.args, phrase, rest, found, tc.phrase, tc.rest, tc.found)
		}
	}
}

func TestRepairPhrase(t *testing.T) {
	for _, tc := range []struct {
		typed   string
		phrase  string
		changed bool
	}{
		{"DUSK PINE ECHO GUST 42", "DUSK PINE ECHO GUST 42", false},
		{"  dusk  pine echo gust 42 ", "DUSK PINE ECHO GUST 42", false},
		{"steal-annex-alley-proud-71", "STEAL ANNEX ALLEY PROUD 71", true},
		{"STEAL_ANNEX_ALLEY_PROUD_71", "STEAL ANNEX ALLEY PROUD 71", true},
		{"steal, annex, alley, proud, 71", "STEAL ANNEX ALLEY PROUD 71", true},
		{"steal-annex alley,proud_71", "STEAL ANNEX ALLEY PROUD 71", true},
		// Not the generated shape either way: used as typed.
		{"my-own-secret", "MY-OWN-SECRET", false},
		{"dusk-pine-echo-42", "DUSK-PINE-ECHO-42", false},
		{"DUSK PINE ECHO GUST 4", "DUSK PINE ECHO GUST 4", false},
		{"DUSK PINE ECHO GU5T 42", "DUSK PINE ECHO GU5T 42", false},
	} {
		phrase, changed := repairPhrase(tc.typed)
		if phrase != tc.phrase || changed != tc.changed {
			t.Errorf("%q: %q changed=%v, want %q changed=%v", tc.typed, phrase, changed, tc.phrase, tc.changed)
		}
		// Whatever is returned is what key derivation normalises it to.
		if phrase != passphrase.Normalize(phrase) {
			t.Errorf("%q: %q is not in normal form", tc.typed, phrase)
		}
	}
}

func TestPhraseNotices(t *testing.T) {
	if got := phraseNotices("STEAL ANNEX ALLEY PROUD 71"); got != nil {
		t.Errorf("a clean passphrase got notices: %q", got)
	}
	got := strings.Join(phraseNotices("STEAL ANEX ALLEY PROUD 71"), "\n")
	if got != "ANEX is not one of the words AirPipe uses; the closest one is ANNEX." {
		t.Errorf("notice: %q", got)
	}
	if got := phraseNotices("STEAL ANNEX ALLEY PROUD"); len(got) != 1 || !strings.Contains(got[0], "two-digit number") {
		t.Errorf("missing number: %q", got)
	}
}

func TestPhraseAndDest(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	for _, dir := range []string{"42", "downloads"} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile("afile", []byte("x"), 0o600)
	words := []string{"STEAL", "ANNEX", "ALLEY", "PROUD"}
	const full = "STEAL ANNEX ALLEY PROUD 42"

	for _, tc := range []struct {
		name    string
		args    []string
		out     string
		env     map[string]string
		stdin   string
		tty     bool
		phrase  string
		dest    string
		usage   string // part of the usage error, when one is expected
		message string // part of what is printed
	}{
		{name: "five arguments", args: append(slices.Clone(words), "42"), phrase: full, dest: "."},
		{name: "a folder named 42 stays out of it", args: append(slices.Clone(words), "42"), phrase: full, dest: "."},
		{name: "directory after the number", args: append(slices.Clone(words), "42", "downloads"), phrase: full, dest: "downloads"},
		{name: "the folder named 42 as the directory", args: append(slices.Clone(words), "42", "42"), phrase: full, dest: "42"},
		{name: "one quoted argument", args: []string{full, "downloads"}, phrase: full, dest: "downloads"},
		{name: "dashes", args: []string{"steal-annex-alley-proud-42"}, phrase: full, dest: ".", message: "Reading it as: " + full},
		{name: "--out", args: append(slices.Clone(words), "42"), out: "downloads", phrase: full, dest: "downloads"},
		{name: "missing directory", args: append(slices.Clone(words), "42", "nodir-xyz"), usage: "the directory nodir-xyz does not exist"},
		{name: "missing --out", args: append(slices.Clone(words), "42"), out: "nodir-xyz", usage: "the directory nodir-xyz does not exist"},
		{name: "a file as the directory", args: append(slices.Clone(words), "42", "afile"), usage: "afile is a file"},
		{name: "directory twice", args: append(slices.Clone(words), "42", "downloads"), out: "42", usage: "given twice"},
		{name: "too many arguments", args: append(slices.Clone(words), "42", "downloads", "more"), usage: "unexpected arguments"},
		{name: "a word off the list", args: []string{"STEAL", "ANEX", "ALLEY", "PROUD", "42"}, phrase: "STEAL ANEX ALLEY PROUD 42", dest: ".", message: "the closest one is ANNEX"},
		{name: "no number, directory last", args: append(slices.Clone(words), "downloads"), phrase: "STEAL ANNEX ALLEY PROUD", dest: "downloads", message: "two-digit number"},
		{name: "from the environment", env: map[string]string{"AIRPIPE_PASSPHRASE": "steal annex alley proud 42"}, phrase: full, dest: "."},
		{name: "environment and a directory", args: []string{"downloads"}, env: map[string]string{"AIRPIPE_PASSPHRASE": full}, phrase: full, dest: "downloads"},
		{name: "arguments win over the environment", args: []string{"DUSK", "PINE", "ECHO", "GUST", "17"}, env: map[string]string{"AIRPIPE_PASSPHRASE": full}, phrase: "DUSK PINE ECHO GUST 17", dest: "."},
		{name: "asked on a terminal", stdin: "steal annex alley proud 42\n", tty: true, phrase: full, dest: ".", message: "Passphrase: "},
		{name: "nothing typed at the prompt", stdin: "\n", tty: true, usage: "no passphrase was entered"},
		{name: "nothing given, no terminal", usage: "give the passphrase"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var errw lockedBuffer
			c := newCLI(strings.NewReader(tc.stdin), &errw, &errw, envFrom(tc.env))
			c.stdinTTY = tc.tty
			phrase, dest, err := c.phraseAndDest(context.Background(), tc.args, tc.out)
			if tc.usage != "" {
				if err == nil || classify(err).code != exitUsage || !strings.Contains(err.Error(), tc.usage) {
					t.Fatalf("error %v, want a usage error with %q", err, tc.usage)
				}
				return
			}
			if err != nil || phrase != tc.phrase || dest != tc.dest {
				t.Fatalf("phrase %q dest %q err %v; want %q %q", phrase, dest, err, tc.phrase, tc.dest)
			}
			if !strings.Contains(errw.String(), tc.message) {
				t.Errorf("printed %q, want %q in it", errw.String(), tc.message)
			}
		})
	}
}

// A passphrase nobody sent under is answered at once with exit 3: the relay
// says the room is empty, so there is nothing to wait for.
func TestDownloadNotFoundIsFast(t *testing.T) {
	srv := startRelay(t)
	start := time.Now()
	r := runCLI(t, nil, "", "--relay", srv.URL, "download", "DUSK", "PINE", "ECHO", "GUST", "42")
	took := time.Since(start)
	if r.code != exitNotFound {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	const want = "No transfer found for that passphrase. It may have expired (stored files last 10 minutes), the sender may have closed, or a word is mistyped."
	if !strings.Contains(r.stderr, want) {
		t.Errorf("stderr:\n%s", r.stderr)
	}
	if took > 3*time.Second {
		t.Errorf("took %s", took)
	}
	if r.stdout != "" {
		t.Errorf("stdout: %q", r.stdout)
	}
}

// withRoomAnswer puts a relay behind a handler that answers /room itself.
func withRoomAnswer(t *testing.T, relayURL string, answer func(w http.ResponseWriter)) string {
	t.Helper()
	inner := strings.TrimPrefix(relayURL, "http://")
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/room/") {
			answer(w)
			return
		}
		if r.URL.Path == "/health" {
			json.NewEncoder(w).Encode(map[string]any{"version": "vX", "protocol_version": 4, "expiry_seconds": 600})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/ws/") {
			// Pass the websocket through by hand: copy frames both ways.
			up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
			client, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer client.Close()
			back, _, err := websocket.DefaultDialer.Dial("ws://"+inner+r.URL.Path, nil)
			if err != nil {
				return
			}
			defer back.Close()
			go func() {
				for {
					kind, data, err := client.ReadMessage()
					if err != nil {
						back.Close()
						return
					}
					back.WriteMessage(kind, data)
				}
			}()
			for {
				kind, data, err := back.ReadMessage()
				if err != nil {
					var closeErr *websocket.CloseError
					if errors.As(err, &closeErr) {
						client.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(closeErr.Code, closeErr.Text))
					}
					return
				}
				client.WriteMessage(kind, data)
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(front.Close)
	return front.URL
}

// A relay that does not answer /room is joined, and when no sender writes
// anything the wait for the first frame ends with the same exit status.
func TestDownloadWithoutRoomStatusWaitsForTheFirstFrame(t *testing.T) {
	srv := startRelay(t)
	front := withRoomAnswer(t, srv.URL, func(w http.ResponseWriter) { http.NotFound(w, nil) })

	var out, errw lockedBuffer
	c := newCLI(strings.NewReader(""), &out, &errw, envFrom(map[string]string{"AIRPIPE_STUN": "none"}))
	c.firstMessageWait = 300 * time.Millisecond
	code := c.run(context.Background(), []string{"--relay", front, "download", "DUSK", "PINE", "ECHO", "GUST", "42"})
	if code != exitNotFound || !strings.Contains(errw.String(), "No transfer found for that passphrase.") {
		t.Fatalf("exit %d\n%s", code, errw.String())
	}
}

// When the relay reports a waiting sender but the room filled up before this
// side joined, the message names what happened.
func TestDownloadIntoAFullRoom(t *testing.T) {
	srv := startRelay(t)
	front := withRoomAnswer(t, srv.URL, func(w http.ResponseWriter) { w.Write([]byte(`{"waiting":true}`)) })
	const phrase = "DUSK PINE ECHO GUST 42"
	token := passphrase.Derive(phrase).Token
	for i := 0; i < 2; i++ {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/"+token, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	r := runCLI(t, map[string]string{"AIRPIPE_STUN": "none"}, "", "--relay", front, "download", phrase)
	if r.code != exitError || !strings.Contains(r.stderr, "Someone else is already receiving this transfer.") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
}

// A second receiver of a live transfer is told that someone else is
// receiving it, not that no transfer exists. The room's two clients are real
// and /room is answered by the relay itself.
func TestDownloadWhileAnotherReceiverIsConnected(t *testing.T) {
	srv := startRelay(t)
	const phrase = "DUSK PINE ECHO GUST 42"
	token := passphrase.Derive(phrase).Token
	for i := 0; i < 2; i++ {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/"+token, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	// The relay places a client after the upgrade; wait until both count.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(srv.URL + "/room/" + token)
		if err != nil {
			t.Fatal(err)
		}
		var st struct{ Full bool }
		json.NewDecoder(resp.Body).Decode(&st)
		resp.Body.Close()
		if st.Full {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the relay never reported the room as full")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r := runCLI(t, map[string]string{"AIRPIPE_STUN": "none"}, "", "--relay", srv.URL, "download", phrase)
	if r.code != exitError || !strings.Contains(r.stderr, "Someone else is already receiving this transfer.") ||
		strings.Contains(r.stderr, "No transfer found") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
}

// A passphrase typed with dashes and in lower case fetches what was sent
// under the generated form.
func TestDownloadRepairsThePassphrase(t *testing.T) {
	srv := startRelay(t)
	file, content := randomFile(t, "note.bin", 70<<10)
	send := runCLI(t, nil, "", "--relay", srv.URL, "send", file)
	if send.code != exitOK {
		t.Fatalf("send: exit %d\n%s", send.code, send.stderr)
	}
	phrase := downloadLine.FindStringSubmatch(send.stdout)[1]
	typed := strings.ToLower(strings.ReplaceAll(phrase, " ", "-"))
	dest := t.TempDir()
	get := runCLI(t, nil, "", "--relay", srv.URL, "download", typed, "-o", dest)
	if get.code != exitOK {
		t.Fatalf("download %s: exit %d\n%s", typed, get.code, get.stderr)
	}
	if !strings.Contains(get.stderr, "Reading it as: "+phrase) {
		t.Errorf("stderr has no notice:\n%s", get.stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "note.bin")); !bytes.Equal(got, content) {
		t.Error("the downloaded file differs")
	}
}

// A destination that does not exist ends the command before any request:
// the relay address here answers nothing.
func TestMissingDestinationStopsBeforeTheNetwork(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	for _, args := range [][]string{
		{"download", "DUSK", "PINE", "ECHO", "GUST", "42", "nodir-xyz"},
		{"download", "-o", "nodir-xyz", "DUSK", "PINE", "ECHO", "GUST", "42"},
		{"receive", "nodir-xyz"},
		{"receive", "--out", "nodir-xyz"},
	} {
		r := runCLI(t, nil, "", append([]string{"--relay", closedURL}, args...)...)
		if r.code != exitUsage || !strings.Contains(r.stderr, "the directory nodir-xyz does not exist") {
			t.Errorf("%q: exit %d\n%s", args, r.code, r.stderr)
		}
	}
}
