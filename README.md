# shared-tsserver

shared-tsserver is a local TypeScript language service for reviewing Git commits. One process per user serves multiple commit views. It reads source from Git objects and uses dependencies already installed in a checkout you select. It shares parsing and binding across views. Each view has its own module resolution and type checker. This project is independent of Microsoft.

## Install

Starting with the first release, install with Node.js 22 or later and npm. The package selects a native executable through an optional dependency. Installation runs no scripts.

```sh
npm install -g shared-tsserver
shared-tsserver version --json
```

You can also download the asset for your OS and CPU from the [releases page](https://github.com/selenehyun/shared-tsserver/releases). The four assets cover macOS and Linux on arm64 and x64. Compare the compressed file's byte count and SHA-256 with its entry in the same release's `latest.json`. Then unpack the verified file into a directory on your PATH. This example assumes the downloaded file is `shared-tsserver-darwin-arm64.gz` and `$HOME/.local/bin` is on your PATH.

```sh
mkdir -p "$HOME/.local/bin"
tmp=$(mktemp "$HOME/.local/bin/.shared-tsserver.XXXXXX")
gzip -dc shared-tsserver-darwin-arm64.gz > "$tmp" && chmod 755 "$tmp" && mv "$tmp" "$HOME/.local/bin/shared-tsserver"
shared-tsserver version --json
```

Verdict can use an installation on PATH. Clients use [protocol v1](docs/protocol.md) and the same per-user Unix socket. They must complete the protocol handshake before reuse. Leave an incompatible process running. The daemon exits after 10 minutes without a client that completed the handshake. If you reach the socket just as it closes, reconnect and let the usual on-demand start retry. Linux runtime verification requires passing the native arm64 and x64 jobs in the Verify and release workflow. Windows has no release asset or supported socket transport.

The macOS assets carry an ad-hoc signature. That signature validates the executable after programmatic unpacking. A browser download can attach quarantine, and normal Gatekeeper distribution needs a Developer ID signature and [Apple notarization](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution).

## Behavior and limits

The server uses a pinned TypeScript compiler and supports hover, definitions and paged references. Reference counts depend on the selected project, declaration inclusion and result limit. A search outside its requested project scope may be incomplete. The donor must already have its dependencies installed. Matching lockfiles identify the intended versions; keep the donor's installation stable during a view. Git pack indexes have a 64 MiB total on-disk budget per object directory, and a packed object read can traverse up to 32 objects in a delta chain. The soft Go memory budget defaults to 2,048 MiB. The server evicts inactive views under pressure. A named references request may specify up to 16 projects and return up to 25,000 locations.

## Develop

Use Go 1.27.0, Git and Python 3. Run `sh scripts/upstream.sh build` to fetch the pinned TypeScript source and build the local executable. Run `sh scripts/upstream.sh` to compare upstream compiler, project, API, LSP and Fourslash test outcomes. The socket check compares a configured fixture with the official compiler and exercises reconnection and simultaneous starts.

On macOS, `python3 scripts/release.py 0.1.0 dist` builds all four compressed assets and the manifest. The release workflow rebuilds and byte-compares the artifacts, then verifies them on all four native runner platforms. Set up the protected `release` environment and enable immutable releases before pushing a release tag.

## First npm release

The owner sets up a public GitHub repository and the protected `release` environment. Keep unreviewed commits from creating release tags. On npmjs.com, the owner needs publishing rights for five packages.

- `shared-tsserver`
- `shared-tsserver-darwin-arm64`
- `shared-tsserver-darwin-x64`
- `shared-tsserver-linux-arm64`
- `shared-tsserver-linux-x64`

A name must exist before its trusted publisher can be configured. For a new name, build a distinct bootstrap version with `scripts/release.py` and stage the five directories produced by `scripts/npm-pack.py` with `npm stage publish --tag bootstrap` from each directory. Use npm 11.15.0 or later and the owner's local session. Review and approve the staged package in **Staged Packages** on npmjs.com with 2FA. Use a temporary dist-tag and leave the first real release version available for the tag workflow. This avoids a direct manual publish of the release version. [Staged publishing](https://docs.npmjs.com/staged-publishing/)

For each package, open **Settings → Trusted publishing** and add **GitHub Actions**. Enter owner `selenehyun`, repository `shared-tsserver`, workflow `release.yml`, and environment `release`. Select `npm publish` under **Allowed actions**. Then create the first release tag from the reviewed public branch. After the first successful trusted publish, the owner can restrict token publishing in package settings. The workflow uses GitHub OIDC and provenance. It needs no npm token. [Trusted publishing](https://docs.npmjs.com/trusted-publishers/)

[Apache-2.0 license](LICENSE), [TypeScript notices](NOTICE), and [dependency licenses](cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt). The executable also prints dependency notices with `shared-tsserver licenses`.
