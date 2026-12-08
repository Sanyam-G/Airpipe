<h1><picture><source media="(prefers-color-scheme: dark)" srcset="web/assets/airpipe-logo-dark.svg"><img src="web/assets/airpipe-logo-light.svg" alt="AirPipe" height="48"></picture></h1>

Send a file to any device by sharing a passphrase. It streams straight from one machine to the other, encrypted end to end. The relay that connects the two ends only handles encrypted data.

![AirPipe: the sender and receiver swap an encrypted offer and answer through the relay, then the file streams directly over WebRTC, encrypted end to end; the relay never gets the key](web/assets/airpipe-flow.svg)

**Try it:** [airpipe.sanyamgarg.com](https://airpipe.sanyamgarg.com)

## Install

```bash
# Linux and macOS: downloads the latest release, checks it against the
# release's SHA256SUMS when it has one, installs to /usr/local/bin (or ~/.local/bin)
curl -fsSL https://airpipe.sanyamgarg.com/install.sh | sh

# into another directory
curl -fsSL https://airpipe.sanyamgarg.com/install.sh | sh -s -- -p ~/bin

# Homebrew
brew install sanyam-g/airpipe/airpipe

# with Go
go install github.com/Sanyam-G/Airpipe/v5/cmd/airpipe@latest
```

```powershell
# Windows (PowerShell); use arm64 in place of amd64 on an ARM machine
irm https://github.com/Sanyam-G/Airpipe/releases/latest/download/airpipe-windows-amd64.exe -OutFile airpipe.exe
```

Releases exist for Linux, macOS and Windows on amd64 and arm64. Releases after v5.1.0 also carry a `SHA256SUMS` file and a build provenance attestation ([how to verify](docs/release-process.md#verifying-a-download)); v5.1.0 and older have neither. `airpipe update` replaces the binary with the latest release (`airpipe update --check` only looks); with Homebrew, use `brew upgrade airpipe`.

v5 changed how a passphrase becomes a key, so v5 can't exchange files with v4 or older, and a v5 relay turns older clients away with a message to update. Update both ends.

## Commands

```bash
airpipe send report.pdf              # asks: direct or mailbox; prints a passphrase and a QR code
airpipe send -d file1.txt photos/    # direct: several files one after another, a folder as one zip
airpipe send -m notes.txt            # mailbox: the relay keeps the encrypted file for the receiver
airpipe download DUSK PINE ECHO GUST 42
airpipe download dusk-pine-echo-gust-42 -o ~/Downloads
airpipe receive ./incoming           # wait for someone to send to you; prints a passphrase and a QR code
airpipe update                       # replace this binary with the latest release
```

`airpipe help <command>` describes each command in full.

| Flag | On | What it does |
|---|---|---|
| `-d`, `--direct` | `send` | Deliver directly, device to device. The same as `--mode p2p`. |
| `-m`, `--mailbox` | `send` | Store the encrypted files on the relay for a receiver who is not online yet. The same as `--mode mailbox`. |
| `--mode p2p\|mailbox` | `send` | The long form of the two above. Without any of them `send` asks on a terminal and uses mailbox in a script. |
| `--stay-open` | `send`, `download`, `receive` | Keep the connection after a batch and send or wait for more. Both sides need it. |
| `--no-p2p` | `send`, `download`, `receive` | Skip the direct connection and pass the encrypted data through the relay. Use it on networks where the direct attempt only costs time. |
| `-o`, `--out <dir>` | `download`, `receive` | Save into this directory. |
| `--no-qr` | `send`, `receive` | Do not draw the QR code. |
| `--link` | `send`, `receive` | Also print the link the QR code holds. |
| `--check` | `update` | Print whether a newer release exists and change nothing. |
| `--force` | `update` | Install the latest release even when this binary is newer. |
| `--relay <url>` | every command | Use this relay. |
| `--quiet` | every command | Print only results (stdout) and errors (stderr). |
| `--verbose` | every command | After a failure, also print the underlying error. |

| Variable | What it does |
|---|---|
| `AIRPIPE_RELAY` | Relay address, the same as `--relay`. |
| `AIRPIPE_MODE` | `p2p` or `mailbox`: how `send` delivers, the same as `--mode`. |
| `AIRPIPE_NO_P2P=1` | The same as `--no-p2p` on every command. |
| `AIRPIPE_PASSPHRASE` | The passphrase for `download`, in place of typing it. |
| `AIRPIPE_STUN` | Comma-separated STUN servers (`host:port`) for the direct connection, or `none` for local network addresses only. |
| `NO_COLOR` | Any value switches colours off. |

When output is not a terminal (a pipe, a file), airpipe prints plain lines: status on stderr, results on stdout. Scripts can tell failures apart by the exit status:

| Status | Meaning |
|---|---|
| 0 | Done. |
| 1 | Any failure not listed below. |
| 2 | Wrong flags or arguments, or a path that does not exist. |
| 3 | No transfer for the passphrase: it expired, was mistyped, or nobody joined in time. |
| 4 | The relay is unreachable, refused the request or speaks another protocol version. |
| 5 | Larger than the relay stores, or the relay is full. |
| 6 | The other side disconnected before the transfer finished. |
| 130 | Interrupted with Ctrl+C. |

**What the direct path shows.** To find a route, each side asks the STUN servers (`stun.l.google.com`, `stun1.l.google.com`, `stun.cloudflare.com`, or the ones in `AIRPIPE_STUN`) for its public address, and the two sides exchange their public and local network addresses, encrypted with the transfer key, through the relay. The other side of a direct transfer therefore learns your addresses, and the STUN hosts receive a request from you. `--no-p2p` avoids both: the encrypted data then goes through the relay, which receives your address as any server does.

## How it works

The sender picks a file and gets a passphrase like `DUSK PINE ECHO GUST 42`. The receiver enters it on the website, in the terminal (`airpipe download DUSK PINE ECHO GUST 42`), or by scanning the QR. The file then transfers directly between the two devices, encrypted the whole way.

If the receiver is offline, the sender can use **mailbox** mode: the relay holds the encrypted file for 10 minutes until it's picked up. Same passphrase either way. The receiver never has to know which mode was used.

## Getting past NAT

Two devices on home or office networks usually can't reach each other directly. Each one sits behind a router doing NAT, which drops connections it didn't expect, so neither side can just dial the other.

AirPipe gets around this the way peer-to-peer normally does. Both devices open an **outbound** connection to the relay (outbound traffic passes through NAT freely), and the relay introduces them. Over that channel they run a short **handshake**, trading their public addresses and candidate routes until they find a path that punches through both NATs. Once it's open the file flows **directly** between them and the relay drops out.

If the NATs are too strict to punch through, the transfer falls back to the relay, which forwards the encrypted bytes. They stay encrypted with the key derived from the passphrase.

## Browser to browser

Open [`/live`](https://airpipe.sanyamgarg.com/live) for a passphrase + QR, no install on either side. The receiver enters it at the homepage and the file transfers between the two browsers.

## Self-host

```bash
docker run -p 8080:8080 ghcr.io/sanyam-g/airpipe-relay
```

One Go binary bundling the web pages, fonts and install script. Or clone and `docker compose up -d` (ships an opt-in Watchtower auto-updater). Images built after v5.1.0 are also tagged `:sha-<commit>`, and releases are tagged `:vX.Y.Z`, so a deployment can be pinned or [rolled back](docs/release-process.md#rolling-the-relay-back).

Point the CLI at your relay with `export AIRPIPE_RELAY=https://your-server.example` (or `--relay` per call). Tunables, all optional:

| Var | Default | Notes |
|---|---|---|
| `PORT` | `8080` | |
| `AIRPIPE_LISTEN` | every interface on `PORT` | Full listen address, e.g. `127.0.0.1:8080` behind a reverse proxy on the same host. |
| `AIRPIPE_LOG_FORMAT` | `json` | `text` prints readable lines instead of JSON. |
| `AIRPIPE_ALLOWED_ORIGINS` | same-origin | Extra origins if pages serve from another domain. `*` = any. |
| `AIRPIPE_RATE_LIMIT_PER_MIN` | `60` | |
| `AIRPIPE_MAX_UPLOAD_MB` | `500` | Mailbox size cap. |
| `AIRPIPE_MAX_STORE_MB` | `2048` | Total disk the relay uses for mailboxes. Uploads past it get a 507 until files expire. |
| `AIRPIPE_FILE_EXPIRY` | `10m` | Mailbox expiry (Go duration). |
| `AIRPIPE_MAX_WAIT` | `30m` | How long one client may wait in a room for the other side. Reported on `/health` as `max_wait_seconds`. |
| `AIRPIPE_UPLOAD_WINDOW` | `30s` | An upload that delivers under 240 KiB in one window is ended (408). |
| `AIRPIPE_UPLOAD_MAX_DURATION` | `2h` | Longest a single upload may run. |
| `AIRPIPE_MINIMAL_UI` | off | Serve just the send/receive page at `/` instead of the full site. |
| `AIRPIPE_PUBLIC_STATS` | off | Expose `/metrics` and live stats in `/health` publicly. |
| `AIRPIPE_TRUST_PROXY_HEADERS` | off | Rate-limit by `Cf-Connecting-Ip` / `X-Forwarded-For`. Set only behind a proxy that strips client-sent copies; required behind a tunnel, or every visitor shares one limit. |
| `AIRPIPE_CLIENT_IP_HEADER` | unset | Name of the one header your proxy sets to the client's address, for example `Cf-Connecting-Ip`. When set it is the only header read (its last element, if it is a list). A value that is not an address is ignored. |
| `AIRPIPE_PUBLIC_URL` | from the request | The address people reach the relay at, as `https://host[:port]`. Used in `/install.sh`, `robots.txt` and `sitemap.xml`. Without it the request's scheme and Host are used, and only when they are a plain `http(s)://host[:port]`. |
| `AIRPIPE_CSP` | `enforce` | The pages are sent with a Content-Security-Policy that allows only what they ship with. `report-only` sends it without enforcing it, `off` sends none. |

`/health` (JSON) always reports the relay's limits, which the web UI reads, and its protocol version, which the CLI checks before each transfer. Uptime, active-file counts, and Prometheus `/metrics` stay private unless you set `AIRPIPE_PUBLIC_STATS`.

### Behind a reverse proxy

The relay serves plain HTTP and needs a proxy or tunnel in front for TLS. Three things have to pass through: websocket upgrades on `/ws/`, upload bodies up to `AIRPIPE_MAX_UPLOAD_MB` on `/upload`, and connections that stay open for as long as a transfer runs.

```nginx
server {
    listen 443 ssl;
    server_name relay.example.com;
    # ssl_certificate ...; ssl_certificate_key ...;

    client_max_body_size 600m;          # above AIRPIPE_MAX_UPLOAD_MB plus encryption overhead
    proxy_request_buffering off;        # hand uploads to the relay as they arrive

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;       # websocket
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;                  # the relay compares Origin with Host
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 1h;                        # a waiting sender or a long transfer
        proxy_send_timeout 1h;
    }
}
```

```
# Caddy does the websocket upgrade and the headers by default
relay.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Then tell the relay about the proxy:

- `AIRPIPE_LISTEN=127.0.0.1:8080` so only the proxy reaches it.
- `AIRPIPE_CLIENT_IP_HEADER=X-Real-IP` (the header your proxy sets, `Cf-Connecting-Ip` behind Cloudflare). Without it every visitor shares one rate limit, because every request comes from the proxy's address.
- `AIRPIPE_PUBLIC_URL=https://relay.example.com` so the install script and the sitemap carry the public address.
- `AIRPIPE_ALLOWED_ORIGINS` only when the pages are served from a different origin than the relay. A websocket that fails with 403 means the `Host` header that reaches the relay differs from the page's origin: pass `Host` through, or list the origin here.

## Encryption

Files are encrypted with NaCl secretbox (XSalsa20-Poly1305, 256-bit key). The direct path also runs inside WebRTC's DTLS.

A passphrase is four words from a 1024-word list plus a number from 10 to 99, about 10^14 possibilities. The CLI and the browser both run it through PBKDF2-HMAC-SHA256 with 600,000 iterations and a fixed salt, then split the result with HKDF into the encryption key and the room tokens. The browser uses WebCrypto for this. Each transfer derives them once, which takes well under a second on a laptop.

The relay sees a room token, both IP addresses, sizes and timing, and the ciphertext of mailbox and relayed transfers. It never receives the key. Links and QR codes carry the key after the `#`, and browsers don't send that part to the server. The key in a link is the same one the passphrase produces.

The token comes from the passphrase, so whoever runs the relay can still guess passphrases offline and check each guess against the token. Each guess costs a full PBKDF2 run. On one high-end GPU, trying every passphrase takes on the order of 200 years, about 100 on average. An attacker with many GPUs and a specific target can still get there. For files that need more than that, use a relay you run or trust. A PAKE handshake, which would stop offline guessing, is planned.

## Stack

Go relay (gorilla/websocket, pion/webrtc), embedded HTML/CSS/JS frontend (tweetnacl.js in the browser), Docker, optional Cloudflare Tunnel. Single static binary.

## Star History

<img alt="Star History Chart" src="https://raw.githubusercontent.com/Sanyam-G/Sanyam-G/main/assets/star-history-airpipe.svg" />

## License

MIT
