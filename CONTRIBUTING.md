# Contributing

Issues and pull requests are welcome. For anything larger than a fix, open an
issue first so the approach can be agreed before you write it.

## Build and test

Go 1.27 or newer; Node 24 or newer for the page scripts.

```sh
go build ./...
go vet ./...
go test -race ./...                          # unit tests and in-process transfers

go test -tags e2e ./test/e2e                 # transfers between built binaries
node --test 'internal/relay/static/test/*.test.mjs'   # the pages' scripts
```

The compatibility test runs this tree against a released CLI and relay in
both directions. Build them from the latest tag and point the test at them:

```sh
git worktree add --detach ../airpipe-released "$(git tag --list 'v*' --sort=-v:refname | head -n 1)"
(cd ../airpipe-released && go build -o airpipe-released ./cmd/airpipe && go build -o relay-released ./cmd/relay)
AIRPIPE_COMPAT_CLI=$PWD/../airpipe-released/airpipe-released \
AIRPIPE_COMPAT_RELAY=$PWD/../airpipe-released/relay-released \
go test ./test/compat
```

A released client must keep working with a new relay and the other way
round. A change to key derivation, tokens, message framing or what the relay
can observe breaks that and needs an issue first.

Files that are generated from the code:

```sh
go test ./cmd/airpipe -update                          # help and usage texts in cmd/airpipe/testdata
go test ./internal/relay -run TestBrowserVectors -update   # vectors the node tests read
```

`install.sh` at the root is `internal/relay/static/install.sh` without the
parts marked `relay-only`; edit the latter and remove the marked parts to get
the former (a test compares them).

To try a change by hand, run a relay locally and point the CLI at it:

```sh
AIRPIPE_LISTEN=127.0.0.1:8080 AIRPIPE_LOG_FORMAT=text go run ./cmd/relay
go run ./cmd/airpipe --relay http://127.0.0.1:8080 send -d some-file
```

## Commits

- One purpose per commit, with its test.
- Subject: lowercase `area: what changed`, written as a statement of what is
  now true, for example `download: a passphrase nobody sent under is answered
  at once`. Areas in use: `cli`, `send`, `download`, `receive`, `update`,
  `relay`, `web`, `transfer`, `install`, `test`, `ci`, `release`, `deps`,
  `docs`.
- The body says why, and what was observed before the change when it fixes
  something.

## Workflows

Actions are pinned to commit SHAs. Check a workflow change with
[actionlint](https://github.com/rhysd/actionlint) before pushing.
[docs/release-process.md](docs/release-process.md) describes how a release is
cut.
