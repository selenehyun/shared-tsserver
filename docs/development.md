# Development

## Build

You need Go 1.27.0, Git and Python 3. The script sets `GOTOOLCHAIN`, so an older Go that supports toolchain downloads fetches 1.27.0 by itself.

```sh
sh scripts/upstream.sh build
bin/shared-tsserver version --json
```

The first build downloads the pinned TypeScript source and compiles it, so it takes several minutes and needs a few gigabytes in `.tooling/`. [How the build puts the two together](architecture.md#building-on-a-pinned-typescript).

## Test

| Command | What it checks |
| --- | --- |
| `sh scripts/upstream.sh` | Runs this repository's Go tests. Then runs TypeScript's own compiler, project, API, LSP and Fourslash tests with and without a shared parse cache, and compares every outcome. Updates `bin/` if they match. |
| `python3 scripts/socket-check.py <server> <official tsc>` | Compares answers for a small project with the unmodified compiler. Also starts two servers at once, sends a wrong protocol version, reconnects and restarts. |

To build the unmodified compiler for the second command, run `(cd .tooling/upstream/tsc && go build -o ../../official ./cmd/tsc)` and pass `.tooling/official`.

## Update TypeScript

`upstream.pin` holds the TypeScript commit. `sh scripts/upstream.sh update <commit>` tests another one and writes it to the file only if every check passes.

A weekly workflow does the same for the newest TypeScript commit. It also rejects newly skipped tests, regenerates the license notices, and opens a pull request.
