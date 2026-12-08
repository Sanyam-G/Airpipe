# Security

## Reporting a problem

Please report a vulnerability privately: on the repository page open
**Security**, then **Report a vulnerability**. That opens a private advisory
only the maintainer can read. Do not open a public issue for it.

Include the version (`airpipe version`, or the relay's `/health`), what you
did, and what happened.

Fixes go into the latest release. v5 changed how a passphrase becomes a key,
so v4 and older cannot talk to a current relay and are not updated.

## What AirPipe protects, and what it does not

Files are encrypted on the sending device with NaCl secretbox
(XSalsa20-Poly1305, 256-bit key) and decrypted on the receiving device. The
key comes from the passphrase (PBKDF2-HMAC-SHA256 with 600,000 iterations,
then HKDF) and never leaves the two devices. Links and QR codes carry the key
after the `#`, which browsers do not send to a server.

What reaches the relay:

- a room token derived from the passphrase,
- the IP addresses of both sides,
- sizes and timing,
- the ciphertext of mailbox transfers and of transfers that fall back to the
  relay.

File names, file contents and the key never reach it.

Limits to know about:

- **Passphrase guessing by the relay.** The room token comes from the
  passphrase, so whoever runs the relay can guess passphrases offline and
  check each guess against a token. Each guess costs a full PBKDF2 run and
  there are about 10^14 passphrases; one high-end GPU needs on the order of
  100 years on average. An attacker with many GPUs and one specific target can
  get there. For files that need more, use a relay you run.
- **The web pages come from the relay.** A browser runs the JavaScript the
  relay serves, so a relay operator who changes the pages can read what a
  browser sends or receives. The command line tool runs no code from the
  relay. Use the CLI, or a relay you run, when that matters.
- **The direct path shows addresses.** For a device-to-device transfer the two
  sides exchange their public and local network addresses, and each asks the
  STUN servers for its public address. `--no-p2p` avoids both.
- **Whoever has the passphrase or the link has the file.** A passphrase works
  once for a direct transfer and until the file expires for a mailbox
  transfer.
- **A relay can refuse, drop or reorder what passes through it.** It cannot
  read or change the inside of a chunk: a changed chunk fails to open. A file
  that arrives with missing or extra bytes is not saved. Chunks of equal
  length that arrive in a different order are not detected yet;
  [docs/design/transfer-integrity.md](docs/design/transfer-integrity.md)
  describes the gap and the planned whole-file hash. This applies to data
  that passes through the relay; a direct transfer does not pass through it.

## Dependencies

`govulncheck` runs on every pull request and once a week
(`.github/workflows/ci.yml`), and Dependabot proposes updates weekly. The
scripts and fonts bundled with the relay are listed with their versions and
checksums in `internal/relay/static/VENDORED.json`.

Accepted advisories: none at the moment. An advisory that applies to a
dependency but cannot affect AirPipe would be listed here with the reason.
