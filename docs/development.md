# Development

## Build

You need Go 1.27.0, Git and Python 3. The script sets `GOTOOLCHAIN`, so an older Go that supports toolchain downloads fetches 1.27.0 by itself.

```sh
sh scripts/upstream.sh build
bin/shared-tsserver version --json
```

The first build downloads the pinned TypeScript source and compiles it, so it takes several minutes and needs a few gigabytes in `.tooling/`. Every build stops if a tracked file under `tsc` in that source differs from the pin. One test helper is exempt.

```mermaid
flowchart LR
  pin["upstream.pin<br/>one commit ID"] --> src["TypeScript source<br/>.tooling/upstream"]
  src --> build["go build"]
  hook["Resolver hook<br/>two files replaced"] --> build
  git["go-git with<br/>size limits"] --> build
  own["cmd/shared-tsserver"] --> build
  build --> bin["One executable"]
```

[Architecture](architecture.md#building-on-a-pinned-typescript) explains each part.

## Test

| Command | What it checks |
| --- | --- |
| `sh scripts/upstream.sh` | Runs this repository's Go tests. Then runs TypeScript's own compiler, project, API, LSP and Fourslash suites twice, as they are and with our changes, and compares whether each test passed, failed or was skipped. Updates `bin/` if every suite succeeds both times and the outcomes match. A test skipped both times counts as a match. |
| `python3 scripts/socket-check.py <server> <official tsc>` | Compares answers for a small project with the unmodified compiler. Also starts two servers at once, sends a wrong protocol version, reconnects and restarts. |

In the changed run, every suite uses the resolver hook. The shared parse cache is connected through the LSP test client, so only tests that use that client exercise it.

To build the unmodified compiler for the second command, run `(cd .tooling/upstream/tsc && go build -o ../../official ./cmd/tsc)` and pass `.tooling/official`.

## Update TypeScript

`upstream.pin` holds the TypeScript commit. `sh scripts/upstream.sh update <commit>` tests another one and writes it to the file only if the Go tests pass and that comparison succeeds.

A weekly workflow does the same when TypeScript has a newer commit. It also rejects newly skipped tests, regenerates the license notices, and opens a pull request.
