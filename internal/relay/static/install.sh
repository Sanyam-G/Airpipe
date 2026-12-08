#!/bin/sh
# Installs the airpipe command from the latest release.
#
#   curl -fsSL https://airpipe.sanyamgarg.com/install.sh | sh
#   curl -fsSL https://airpipe.sanyamgarg.com/install.sh | sh -s -- -p ~/bin
#
# -p <dir> (or AIRPIPE_INSTALL_DIR) names the directory to install into.
# Without it the script uses /usr/local/bin, with sudo when that is needed
# and possible, and otherwise ~/.local/bin.
#
# The download is checked against the release's SHA256SUMS file.
set -eu

REPO="https://github.com/Sanyam-G/Airpipe"
# AIRPIPE_RELEASE_URL replaces where the files come from (used by tests).
BASE="${AIRPIPE_RELEASE_URL:-$REPO/releases/latest/download}"
DIR="${AIRPIPE_INSTALL_DIR:-}"
# relay-only:begin
# The relay fills in its own address here, and only when that address is a
# plain http(s)://host[:port]. Empty means: skip the relay step below.
RELAY='__RELAY_URL__'
# relay-only:end

fail() {
    echo "install.sh: $*" >&2
    exit 1
}

while [ $# -gt 0 ]; do
    case "$1" in
        -p)
            [ $# -ge 2 ] || fail "-p needs a directory"
            DIR="$2"
            shift 2
            ;;
        -h|--help)
            echo "usage: install.sh [-p <directory>]"
            exit 0
            ;;
        *)
            fail "unknown argument: $1 (usage: install.sh [-p <directory>])"
            ;;
    esac
done

case "$(uname -s)" in
    Linux) OS=linux ;;
    Darwin) OS=darwin ;;
    MINGW*|MSYS*|CYGWIN*|Windows_NT)
        echo "This script installs on Linux and macOS. On Windows, run this in PowerShell" >&2
        echo "(use arm64 in place of amd64 on an ARM machine):" >&2
        echo "  irm $REPO/releases/latest/download/airpipe-windows-amd64.exe -OutFile airpipe.exe" >&2
        exit 1
        ;;
    *)
        fail "unsupported system: $(uname -s). Releases exist for Linux, macOS and Windows; with Go installed, 'go install github.com/Sanyam-G/Airpipe/v5/cmd/airpipe@latest' builds it anywhere."
        ;;
esac

case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) fail "unsupported architecture: $(uname -m). Releases exist for amd64 and arm64." ;;
esac

command -v curl >/dev/null 2>&1 || fail "curl is needed to download the release"

NAME="airpipe-${OS}-${ARCH}"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

echo "Downloading $NAME..."
# -f: a 404 or an error page must fail here, not get installed as the binary.
curl -fsSL "$BASE/$NAME" -o "$TMP/airpipe" || fail "could not download $BASE/$NAME"

# curl -f exits with 22 when the server answered 404: a release without a
# checksum file. Any other failure stops the install.
status=0
curl -fsSL "$BASE/SHA256SUMS" -o "$TMP/SHA256SUMS" 2>/dev/null || status=$?
if [ "$status" -eq 22 ]; then
    echo "Notice: this release has no SHA256SUMS file, so the download was not verified."
elif [ "$status" -ne 0 ]; then
    fail "could not download $BASE/SHA256SUMS (curl exit $status); nothing was installed"
else
    want=$(awk -v name="$NAME" '$2 == name || $2 == "*" name { print $1; exit }' "$TMP/SHA256SUMS")
    [ -n "$want" ] || fail "SHA256SUMS has no line for $NAME; nothing was installed"
    if command -v sha256sum >/dev/null 2>&1; then
        got=$(sha256sum "$TMP/airpipe" | awk '{ print $1 }')
    elif command -v shasum >/dev/null 2>&1; then
        got=$(shasum -a 256 "$TMP/airpipe" | awk '{ print $1 }')
    else
        got=""
    fi
    if [ -z "$got" ]; then
        echo "Notice: neither sha256sum nor shasum is on this system, so the download was not verified."
    elif [ "$got" != "$want" ]; then
        fail "the download does not match SHA256SUMS (got $got, the release lists $want); nothing was installed"
    else
        echo "Checksum verified."
    fi
fi

# can_write: the directory, or the nearest directory above it that exists,
# takes new files from this user.
can_write() {
    d="$1"
    while [ ! -d "$d" ]; do
        d=$(dirname "$d")
    done
    [ -w "$d" ]
}

# can_sudo: sudo exists and either needs no password now or can ask for one.
can_sudo() {
    command -v sudo >/dev/null 2>&1 || return 1
    sudo -n true 2>/dev/null && return 0
    (: < /dev/tty) 2>/dev/null
}

SUDO=""
PATH_NOTE=""
if [ -z "$DIR" ]; then
    DIR=/usr/local/bin
    if ! can_write "$DIR"; then
        if can_sudo; then
            SUDO=sudo
        else
            DIR="$HOME/.local/bin"
            PATH_NOTE=yes
        fi
    fi
elif ! can_write "$DIR"; then
    can_sudo || fail "cannot write to $DIR and sudo is not available; name another directory with -p"
    SUDO=sudo
fi

if [ -n "$SUDO" ]; then
    echo "Installing into $DIR needs sudo."
fi
$SUDO mkdir -p "$DIR"
# install replaces the file in one step; a running airpipe keeps its old copy.
$SUDO install -m 755 "$TMP/airpipe" "$DIR/airpipe"

echo "Installed $("$DIR/airpipe" version) to $DIR/airpipe"

case ":$PATH:" in
    *":$DIR:"*) ;;
    *) PATH_NOTE=yes ;;
esac
if [ -n "$PATH_NOTE" ]; then
    echo "$DIR is not on your PATH. Add it with:"
    echo "  export PATH=\"$DIR:\$PATH\""
fi

echo "Run: airpipe send <file>"
# relay-only:begin

if [ -n "$RELAY" ] && [ "$RELAY" != "https://airpipe.sanyamgarg.com" ] && [ "$RELAY" != "__RELAY_URL__" ]; then
    case "${SHELL:-}" in
        */zsh)  RC="$HOME/.zshrc" ;;
        */bash) RC="$HOME/.bashrc" ;;
        *)      RC="" ;;
    esac

    echo
    # /dev/tty can exist yet fail to open (no controlling terminal).
    if [ -n "$RC" ] && (: < /dev/tty) 2>/dev/null; then
        printf "Add 'export AIRPIPE_RELAY=%s' to %s? [y/N] " "$RELAY" "$RC"
        read -r REPLY < /dev/tty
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
# relay-only:end
