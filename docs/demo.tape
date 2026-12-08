# Renders the demo in the README: a direct send on the left, the download on
# the right. Run by .github/workflows/demo.yml, which builds airpipe and the
# relay, starts the relay on 127.0.0.1:8080 and puts both on PATH.
#
# Locally: start a relay (AIRPIPE_LISTEN=127.0.0.1:8080 go run ./cmd/relay),
# have airpipe and tmux on PATH, then: vhs docs/demo.tape
#
# The file sent is random data made in the hidden setup; nothing of the
# machine's own files is shown.

Output web/assets/demo.gif

Require airpipe
Require tmux

Set Shell bash
Set FontSize 15
Set Width 1500
Set Height 780
Set Padding 16
Set TypingSpeed 60ms

Hide
Type "export AIRPIPE_RELAY=http://127.0.0.1:8080 PS1='$ ' && cd \"$(mktemp -d)\" && mkdir sender receiver" Enter
Type "head -c 3000000 /dev/urandom > sender/holiday-photos.zip" Enter
# Two panes side by side: the sender on the left, the receiver on the right.
Type "tmux -f /dev/null new-session -d -s demo -x 180 -y 44 -c sender && tmux set -t demo status off && tmux split-window -h -t demo -c \"$PWD/receiver\" && tmux select-pane -t demo:0.0 && clear && tmux attach -t demo" Enter
Sleep 1s
Show

# Left: send directly. The passphrase and the QR code appear.
Type "airpipe send -d holiday-photos.zip" Sleep 400ms Enter
Sleep 3s

# Right: download with the passphrase the sender shows. The hidden step copies
# the passphrase from the left pane, so the tape works for any passphrase.
Hide
Ctrl+B
Type ":"
Type "run-shell \"tmux capture-pane -p -t demo:0.0 | grep -oE '[A-Z]+ [A-Z]+ [A-Z]+ [A-Z]+ [0-9]{2}' | head -n 1 | tr -d '\\n' | tmux load-buffer -\"" Enter
Ctrl+B
Type "o"
Show
Type "airpipe download " Sleep 300ms
Ctrl+B
Type "]"
Sleep 800ms
Enter
Sleep 5s
Screenshot web/assets/demo.png
Type "ls -l" Sleep 300ms Enter
Sleep 3s
