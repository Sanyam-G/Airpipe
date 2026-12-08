#!/bin/sh
set -e

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)

case "$ARCH" in
    x86_64) ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *) echo "Unsupported architecture: $ARCH"; exit 1 ;;
esac

# The relay fills in its own address here, and only when that address is a
# plain http(s)://host[:port]. Empty means: skip the relay step below.
RELAY='__RELAY_URL__'
URL="https://github.com/Sanyam-G/Airpipe/releases/latest/download/airpipe-${OS}-${ARCH}"

echo "Downloading airpipe for ${OS}-${ARCH}..."
TMP=$(mktemp)
trap 'rm -f "$TMP"' EXIT
# -f: a 404 or error page must fail here, not get installed as the binary
curl -fsSL "$URL" -o "$TMP"
chmod 755 "$TMP"

# Install to /usr/local/bin, use sudo if needed
if [ -w /usr/local/bin ]; then
    mv "$TMP" /usr/local/bin/airpipe
    echo "Installed to /usr/local/bin/airpipe"
else
    echo "Need sudo to install to /usr/local/bin"
    sudo mv "$TMP" /usr/local/bin/airpipe
    echo "Installed to /usr/local/bin/airpipe"
fi

echo "Done! Run: airpipe send <file>"

if [ -n "$RELAY" ] && [ "$RELAY" != "https://airpipe.sanyamgarg.com" ] && [ "$RELAY" != "__RELAY_URL__" ]; then
    case "$SHELL" in
        */zsh)  RC="$HOME/.zshrc" ;;
        */bash) RC="$HOME/.bashrc" ;;
        *)      RC="" ;;
    esac

    echo
    # /dev/tty can exist yet fail to open (no controlling terminal).
    if [ -n "$RC" ] && (: < /dev/tty) 2>/dev/null; then
        printf "Add 'export AIRPIPE_RELAY=%s' to %s? [y/N] " "$RELAY" "$RC"
        read REPLY < /dev/tty
        case "$REPLY" in
            [yY]*)
                echo "export AIRPIPE_RELAY=$RELAY" >> "$RC"
                echo "Added. Restart your shell or run: export AIRPIPE_RELAY=$RELAY"
                exit 0
                ;;
        esac
    fi
    echo "To use this relay by default:"
    echo "  export AIRPIPE_RELAY=$RELAY"
fi
