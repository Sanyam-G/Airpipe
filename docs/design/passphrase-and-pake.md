# Passphrase strength, and a design where the relay holds nothing to guess against

Status: design only. Nothing here is implemented. Every part changes key
derivation, tokens or what the relay receives, so every part is a decision for
the maintainer.

Line numbers refer to tag `v5.1.0`.

## What holds today

A generated passphrase is 4 words from a 1024-word list plus a number from 10
to 99 (`internal/passphrase/passphrase.go:16`, word draw at
`internal/passphrase/passphrase.go:19`, number at
`internal/passphrase/passphrase.go:25`). That is 4 x 10 bits + log2(90) =
46.5 bits: about 9.9 x 10^13 possible passphrases.

Everything a transfer uses is derived from the passphrase alone
(`internal/passphrase/passphrase.go:57`):

- PBKDF2-HMAC-SHA256, 600,000 iterations (`internal/passphrase/passphrase.go:43`),
  with one fixed salt for every transfer and every user, `airpipe/v5/kdf`
  (`internal/passphrase/passphrase.go:42`);
- HKDF labels then give the secretbox key, the room and mailbox token
  (`internal/passphrase/passphrase.go:71`) and the receive token.

The web client does the same (`internal/relay/static/airpipe-protocol.js:55`,
salt and iterations at `internal/relay/static/airpipe-protocol.js:59`).

The relay receives the token in the URL of every request
(`internal/relay/server.go:92` to `internal/relay/server.go:97`) and, in
mailbox mode, stores the ciphertext under it. The token is a deterministic
function of the passphrase. So:

1. Whoever has a token (the relay operator, a proxy in front of the relay, a
   log file with request paths) can test passphrase guesses offline: derive,
   compare with the token, and on a match derive the key as well. No further
   contact with anyone is needed. In mailbox mode the ciphertext is stored on
   the relay; in live relay mode the frames pass through it.
2. Because the salt is the same for everyone, the work is not per transfer.
   One table of token to passphrase, computed once, opens every transfer made
   with a generated passphrase, past and future, on every relay.

### What the work costs

Measured here: one derivation takes 68 ms on one core of an Apple M1 Pro
(best of 5 runs of `passphrase.Derive`), 14.7 per second. The whole space on
that core is about 212,000 core-years.

Estimate, not measured here: published GPU benchmark figures for
PBKDF2-HMAC-SHA256 put a current high-end GPU at roughly 10,000 to 20,000
guesses per second at 600,000 iterations. At 15,000 per second the whole
space is about 210 GPU-years: about 2.5 months on 1,000 rented GPUs, once,
for the table that opens everything. One chosen transfer costs half of that
on average.

That is out of reach for a curious operator and within reach of a funded one.
The README's "the relay cannot read your files" is true up to this work
factor, and the document should say the figure.

A second, separate point: the web sender accepts any passphrase of 5 or more
characters (`internal/relay/static/send.html:292`). A person who types their
own short phrase there gets far less than 46.5 bits.

## Part A: more words, as an option (compatible)

`airpipe send --words 5` or `--words 6` generates a longer passphrase:

| Words | Bits | Whole space at 15,000 guesses/s per GPU (estimate) |
|---|---|---|
| 4 (today) | 46.5 | about 210 GPU-years |
| 5 | 56.5 | about 213,000 GPU-years |
| 6 | 66.5 | about 218 million GPU-years |

Nothing on the wire or in the derivation changes: the passphrase is a string
and both sides derive from the string.

### Compatibility of the four pairings

| Sender | Receiver | Result |
|---|---|---|
| v5.1.0 | v5.1.0 | As today, 4 words. |
| v5.1.0 | new | As today, 4 words. |
| new with `--words 5` or `6` | v5.1.0 | Works. The receiver joins every argument into the passphrase and derives from the string, whatever its length (`cmd/airpipe/download.go:34`, `cmd/airpipe/download.go:35`). The web receiver takes the key from the link, or any typed phrase. |
| new | new | Works. |

Cost: one or two more words to read out. It does not remove the shared salt:
the table for 5 words is 1,024 times more work, not impossible in principle.

Whether 5 becomes the default is a product decision (longer to say on the
phone against a larger margin).

## Part B: a salt per transfer (breaking, next protocol version)

The receiver has to know the salt before it can derive anything, and all it
has is the passphrase. So the passphrase is split:

- a short public part, the nameplate (for example the number, widened to 3
  or 4 digits), which is the room and mailbox identifier and is sent to the
  relay as is;
- the secret part (the words), which never leaves the two clients.

The sender asks the relay for a nameplate; the relay answers with a free one
and a random 16-byte salt it stores next to it. The receiver sends the
nameplate, gets the salt, and derives the key from the words and the salt.

What this changes: a table computed in advance is useless, because every
transfer has its own salt. What it does not change: the relay has the salt,
so the relay itself can still test guesses for one chosen transfer once it
has something to test against (a key confirmation message, or the mailbox
ciphertext). The work per transfer stays 2^46.5 derivations.

## Part C: a PAKE, so the relay holds nothing to test guesses against

With a password-authenticated key exchange (SPAKE2 or CPace; magic-wormhole
uses SPAKE2 the same way) the two clients each send one message computed
from the secret words, through the relay, and both arrive at the same strong
session key only when the words match.

- The relay receives the nameplate and two PAKE messages. Those messages do
  not let anyone test a guess offline.
- An active attacker in the relay's position can try one guess per
  connection attempt, against a live counterpart, and a wrong guess is
  visible to both people as a failed transfer. With 40 bits of words that is
  one chance in 10^12 per attempt.
- The session key is fresh per transfer and has full strength, so a recorded
  transfer cannot be opened later even with the passphrase.
- Key confirmation comes with it: a wrong passphrase is reported as "wrong
  passphrase" on both sides before any file name or size is sent.

Because guessing is online only, the passphrase could even become shorter
(magic-wormhole uses a number and two words). That is a later choice.

### Mailbox mode

A PAKE needs both sides present, and in mailbox mode the sender has left.
Two options, to be decided:

1. Mailbox transfers use a random 256-bit key and a random token carried in
   the link and the QR code (the link already carries the key in its
   fragment, `cmd/airpipe/ui.go:37`), and a typed passphrase for mailbox
   keeps the Part B derivation with more words (6 words: 66.5 bits, salted
   per transfer).
2. Mailbox transfers require the link or the QR code and offer no typed
   passphrase.

### Compatibility of the four pairings (Parts B and C)

| Sender | Receiver | Result |
|---|---|---|
| old | old | Works for as long as the relay still serves the v5 routes. |
| old | new | Do not meet: the old side derives a token from the whole passphrase, the new side sends a nameplate. The new client has to say so. It can tell a v5 passphrase by its shape (4 words and a 2-digit number) and fall back to the v5 derivation for it, which keeps this pairing working during the transition. |
| new | old | Does not work: the old receiver cannot take part in the exchange. The old client's version check (`cmd/airpipe/client.go:32`, `cmd/airpipe/client.go:34`) already tells it to update when the relay reports a newer protocol. |
| new | new | The new guarantees. |

The web pages are served by the relay, so they move with the relay.

## Rollout order

1. Say the 46.5-bit figure and what it means in the README and SECURITY
   notes. No code.
2. Part A: `--words 5|6` as an option. Compatible, small.
3. Decide the mailbox question above.
4. Parts B and C together as the next protocol version, in the same release
   as the framing changes in `transfer-integrity.md`: nameplate and salt on
   the relay, PAKE and key confirmation in the Go and web clients, the relay
   serving v5 and v6 side by side for a stated period, new clients falling
   back to v5 for a v5-shaped passphrase during that period.
5. Remove the v5 routes.

## Decisions needed

1. Publish the work-factor figure now?
2. `--words`: option only, or 5 words as the new default?
3. The web sender's own-passphrase field: require a minimum strength, or
   generate only?
4. Which PAKE: SPAKE2 (widest use, an existing Go library and a JavaScript
   one are needed) or CPace (newer, simpler, fewer libraries).
5. Mailbox mode under the new version: link or QR only, or a longer typed
   passphrase.
6. How long the relay serves both versions.
