# Transfer integrity: what a receiver can check, and what "Sent" means

Status: design only. Nothing here is implemented. Each part changes what goes
on the wire, so each part is a decision for the maintainer.

Line numbers refer to tag `v5.1.0`, so they stay valid as the code moves.

## What holds today

Every frame is sealed on its own with NaCl secretbox under the transfer key and
a fresh random 24-byte nonce (`internal/crypto/crypto.go:41`, nonce at
`internal/crypto/crypto.go:45`, seal at `internal/crypto/crypto.go:53`). The
relay passes frames it cannot open (`internal/relay/server.go:171`). So the
relay, or anyone on the path, cannot read a frame and cannot change the inside
of one: a changed frame fails to open (`internal/crypto/crypto.go:57`).

What sealing each frame on its own does not cover is the order and the count
of frames. Nothing ties a frame to its position:

| What a relay does with sealed frames | v5.1.0 receiver | This branch |
|---|---|---|
| Drops one chunk | Saves a shorter file, exit 0 (run: 345,498 of 411,034 bytes saved) | Error, nothing saved |
| Repeats one chunk | Saves a longer file, exit 0 (run: 476,570 bytes saved) | Error, nothing saved |
| Cuts the stream before Complete | Not run | Error, nothing saved (unit test `TestRecvFileShortIsRejected`) |
| Swaps two chunks of equal length | Saves a file of the right size with different content, exit 0 (run) | Same: not detected (run) |
| Replaces a chunk with an equal-length chunk recorded earlier in the same transfer | Not run; nothing in the code checks it | Not run; nothing in the code checks it |

The rows marked "run" were run with a relay that edits the frame stream, a
v5.1.0 sender, and each receiver.

The first three rows are closed by the size check added on this branch (the
receiver enforces the size the sender declared; see
`internal/transfer/integrity_test.go` and `internal/transfer/tamper_test.go`).
The last two need a value, computed over the whole file, that reaches the
receiver authenticated. The swap case is recorded as a known gap in
`TestTamperingRelay`.

Separately, the sender prints "Sent" (`cmd/airpipe/send.go:293`) as soon as it
has written the last frame and, on a direct connection, waited up to 10 s for
its send buffer to empty (`internal/transfer/sender.go:199`). It has no word
from the receiver. A receiver that failed to write the file (disk full, no
permission) or was stopped leaves the sender saying "Sent".

## Part A: a hash of the whole file in the Complete frame

### Change

The sender keeps a running SHA-256 over, in this order:

1. the exact bytes of the Metadata JSON payload it sent for the file, then
2. the plaintext bytes of every chunk, in the order sent.

It puts the 32-byte digest in the payload of the Complete message, which is
empty today (`internal/transfer/protocol.go:91`). The receiver keeps the same
running hash over what it opened. When a Complete payload is 32 bytes long the
receiver compares; on a mismatch it discards the file and reports that the
content was changed in transit. When the payload is empty it behaves as today.

Hashing the Metadata bytes first binds the name and the declared size to the
content. The digest travels inside a sealed frame, so only a holder of the key
can produce it.

### Wire size

A Complete frame is `type (1) | length (4) | payload` sealed with a 24-byte
nonce and a 16-byte tag (`internal/transfer/protocol.go:51`): 5 + 40 = 45 bytes
today, 37 + 40 = 77 bytes with the digest. One frame per file.

### Compatibility of the four pairings

| Sender | Receiver | Result |
|---|---|---|
| v5.1.0 | v5.1.0 | As today. |
| v5.1.0 | new | Complete payload is empty: the receiver accepts the file as today, without the whole-file check. |
| new | v5.1.0 | The receiver never reads the Complete payload: the Go receiver acts on the type alone (`internal/transfer/receiver.go:454`) and the web receiver calls `finishOneFile()` without its payload (`internal/relay/static/download.html:460`, `internal/relay/static/download.html:474`). The file is saved as today. |
| new | new | Checked. Swapped, repeated or replayed chunks are reported and nothing is saved. |

The web sender pages send the same empty Complete
(`internal/relay/static/sender.html:331`, `internal/relay/static/live-send.html:412`)
and need the same change to give web-to-CLI transfers the check.

### What it does not do

A relay can still strip the check for a new pair only by forging a Complete
frame, which it cannot do without the key. It can make an old sender's transfer
look unchecked, because that transfer is unchecked. A receiver cannot tell an
old sender from a downgraded one; closing that needs the next protocol version
(Part C).

### Cost

One SHA-256 pass per side. `openssl dgst -sha256` over a 499 MiB file took
0.33 s on an M1 Pro (1.5 GB/s); the direct path measures about 60 MB/s and
the relay path about 200 MB/s on loopback, so the hash is not the limit.
Memory: 32 bytes of state per file.

### Why this is left for a decision

It changes framing (a payload where there was none). Both mixed pairings were
read in the code above and are expected to work, but they have to be run
against a released binary before this ships: `build/compat/compat.sh` style, all
13 transfers, plus the web receiver in a browser.

## Part B: a sealed acknowledgement, so "Sent" means received

### Change

1. The sender adds `"ack": true` to the Metadata JSON. Receivers parse Metadata
   with `json.Unmarshal` into a struct (`internal/transfer/protocol.go:131`), so
   an unknown field is ignored by v5.1.0.
2. A receiver that reads `"ack": true` sends one sealed frame back after it has
   written and renamed the file: a new message type `Received` (proposed
   `0x05`, unused today, see `internal/transfer/protocol.go:14`) whose payload
   is the 32-byte digest from Part A.
3. The sender waits for that frame after Complete. With it, the sender prints
   "Sent and saved by the receiver". Without it after a short wait (proposed
   5 s after its send buffer emptied), it prints "Sent. The receiver did not
   confirm it was saved (older client, or it stopped)." and still exits 0 when
   the receiver is old, because an old receiver can never confirm.

A receiver sends `Received` only when asked. A v5.1.0 sender on a direct
connection does not read its data channel during a transfer, so frames sent
to it would sit unread in the 32-slot queue on its side.

### Compatibility of the four pairings

| Sender | Receiver | Result |
|---|---|---|
| v5.1.0 | v5.1.0 | As today. |
| v5.1.0 | new | No `"ack"` in Metadata: the receiver sends nothing extra. As today. |
| new | v5.1.0 | The receiver ignores the unknown field and sends no `Received`. The sender waits the short time, then prints the unconfirmed wording. Cost: a few seconds at the end of each transfer to an old client. |
| new | new | The sender prints the confirmed wording, or an error when the receiver reports a failure with the existing Error message (`0x04`). |

The wait in the third row can be removed if the receiver announces itself
first: a new receiver could put one capability byte in the PeerJoin payload,
which the v5.1.0 sender does not read (`internal/transfer/sender.go:77` checks
the type only). That is a second framing change and a separate decision.

### Sender reads

On the relay path a v5.1.0 sender does not read the socket while it sends. A
new sender has to read it (one reader goroutine, as this branch already keeps
during a direct transfer) to receive `Received` and Error frames.

## Part C: the next protocol version

These cannot be added compatibly. They belong in one version bump
(`internal/transfer/protocol.go:31`), together with the passphrase changes in
`passphrase-and-pake.md`.

1. Position bound into every frame. Either a counter nonce (a per-direction
   prefix plus a 64-bit frame counter, so a frame opens only at its position),
   or an AEAD that takes associated data (XChaCha20-Poly1305) with the file
   index and chunk index as associated data. Either removes the need to buffer
   a whole file before knowing a chunk was moved: the frame itself fails.
2. One key per direction, derived with separate HKDF labels, so a frame sent
   by one side cannot be reflected back to it.
3. Key confirmation before any name or size is sent: both sides prove they
   hold the same key in the first exchange, and a wrong passphrase is reported
   as "wrong passphrase" on both sides.
4. The version check. Today a client refuses a relay whose protocol version
   differs in either direction (`cmd/airpipe/client.go:32`,
   `cmd/airpipe/client.go:34`), and a version with a new key derivation gives
   different rooms, so old and new clients would never meet. A new version
   therefore needs the relay to serve both for a period, and `/health` to
   report a range instead of one number.

### Compatibility of the four pairings (for a version bump)

| Sender | Receiver | Result |
|---|---|---|
| old | old | Works for as long as the relay still serves the old version. |
| old | new | Do not pair: different key derivation gives different rooms. The new client has to say "the other side runs an older AirPipe" instead of waiting, which needs the relay's help (for example a second room lookup under the old derivation, answered with a notice only). |
| new | old | Same as above, mirrored. |
| new | new | The new guarantees. |

## Rollout order

1. Part A in the Go sender and receiver, verified when present. Run the mixed
   pairings against `v5.1.0` binaries and the web receiver. Release.
2. Part A in the web sender pages.
3. Part B, after deciding the wait or the PeerJoin capability byte.
4. Part C with the passphrase work, as one protocol version, after a period in
   which the relay serves both.

## Decisions needed

1. Ship Part A as a compatible change in a 5.x release, or hold it for the
   next protocol version?
2. Part B wording when no confirmation arrives, and whether an unconfirmed
   transfer to an old client exits 0.
3. Part B: accept a wait of a few seconds with old receivers, or add the
   capability byte to PeerJoin?
4. Part C: counter nonces with secretbox, or XChaCha20-Poly1305 with
   associated data (a second primitive in the web client)?
5. How long the relay serves two protocol versions.
