# Release process

Two workflows do the work. `ci.yml` checks a commit. `release.yml` calls
`ci.yml` first and publishes only when it passed.

## What runs when

| Event | What happens |
| --- | --- |
| Pull request to `main`, push to another branch | `ci.yml` |
| Push to `main` | `release.yml`: CI, then the relay image is built, started, checked on `/health`, and pushed as `:latest` and `:sha-<commit>` |
| Push of a tag `v*` | The same, the image also gets the tag name, and the CLI is built for six targets and published as a release |
| Monday 06:23 UTC | `ci.yml` again, so a new Go release or a new advisory shows up without a commit |

A deployment that follows `:latest` (the compose file in this repository
does, through watchtower) picks up every push to `main` once CI passed.

## Cutting a release

1. Make sure `main` is green.
2. Tag the commit and push the tag:

   ```sh
   git tag v5.2.0
   git push origin v5.2.0
   ```

3. The `binaries` job builds `airpipe-<os>-<arch>` for linux, darwin and
   windows on amd64 and arm64 with `CGO_ENABLED=0 -trimpath -ldflags "-s -w
   -X main.buildVersion=<tag>"`, runs the linux/amd64 binary, writes
   `SHA256SUMS`, records a build provenance attestation, creates the release
   as a draft with generated notes, uploads all seven files in one step and
   then publishes it. `releases/latest` (which `airpipe update` and
   `install.sh` read) never points at a release that lacks a file.
4. To write the notes by hand, create a draft release for the tag name
   before pushing the tag (`gh release create v5.2.0 --draft --notes-file
   notes.md`). The job then uploads the files to that draft and leaves it a
   draft. Publish it when the notes are done:
   `gh release edit v5.2.0 --draft=false`.
5. Update the Homebrew formula (`url` and `sha256` of the source archive) in
   the tap repository.

If the `binaries` job fails after the draft was created, run it again: it
finds the draft, replaces the files, and leaves it a draft. Publish it with
the command in step 4.

## Verifying a download

```sh
# The file is the one the release lists.
sha256sum -c SHA256SUMS --ignore-missing      # macOS: shasum -a 256 -c SHA256SUMS --ignore-missing

# The file was built by this repository's release workflow.
gh attestation verify airpipe-linux-amd64 --repo Sanyam-G/Airpipe
```

The builds are reproducible: the same commit, tag name and Go version give
the same bytes on any machine.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.buildVersion=v5.2.0" -o airpipe-linux-amd64 ./cmd/airpipe
```

`go version -m airpipe-linux-amd64` prints the Go version a binary was built
with.

## Rolling the relay back

Every image is also pushed under a name that never moves.

```yaml
# docker-compose.yml
services:
  relay:
    image: ghcr.io/sanyam-g/airpipe-relay:sha-0123abc   # or :v5.1.0
```

Pin the image to the last good `:sha-<commit>` or `:vX.Y.Z`, run `docker
compose up -d`, and remove the watchtower label (or stop watchtower) so the
pin stays. `curl https://<relay>/health` shows the version that is running.
Go back to `:latest` once `main` is fixed.

## Checking the deployed relay from the workflow

Set the repository variable `RELAY_HEALTH_URL` (Settings, Secrets and
variables, Actions, Variables) to the relay's health address, for example
`https://relay.example.com/health`. The `verify-deploy` job then waits up
to 10 minutes for that address to report the version that was just pushed
and fails the run when it does not. Without the variable the job is skipped.

## Changing the workflows

- Actions are pinned to commit SHAs with the version in a comment;
  Dependabot proposes updates weekly (`.github/dependabot.yml`).
- `actionlint` checks both files:
  `go run github.com/rhysd/actionlint/cmd/actionlint@latest`.
- The protocol version is guarded by `test/compat`: a change needs an edit of
  `test/compat/testdata/protocol_version` in the same commit, and released
  clients stop working with the new relay.
