# shared-tsserver

One local TypeScript language service that answers hover, definition and reference questions about many Git commits at once, without checking them out.

```mermaid
flowchart TB
  c1[Client] --> d
  c2[Client] --> d
  subgraph d [One daemon per user]
    direction TB
    va["View: commit A<br/>own module resolution and checker"]
    vb["View: commit B<br/>own module resolution and checker"]
    cache[("Parse cache<br/>shared by all views")]
    va --- cache
    vb --- cache
  end
  d -->|source files| git[(Git objects)]
  d -->|installed packages| donor["Donor checkout<br/>node_modules"]
```

**Why it exists.** Reviewing code means asking about types in commits that are not on your disk. A language server normally reads a working tree, so each commit would need its own checkout, its own process and its own parse of mostly identical files.

**How it works.** A client opens a *view* of one commit. The view reads source from Git objects and borrows installed packages from a *donor*, a checkout where you already ran an install. All views live in one process, and a file with the same path and content is parsed once for all of them. [Architecture](docs/architecture.md) follows a request from start to finish.

This project is independent of Microsoft. It builds on a pinned commit of the open-source [TypeScript](https://github.com/microsoft/TypeScript) compiler.

## Install

You need macOS or Linux on arm64 or x64, and Node.js 22 or later.

```sh
npm install -g shared-tsserver
shared-tsserver version --json
```

The package picks a native executable through an optional dependency and runs no install scripts. With pnpm, use version 0.1.1 or later. Yarn Plug'n'Play is not supported.

<details>
<summary>Install without npm</summary>

Download the file for your OS and CPU from the [releases page](https://github.com/selenehyun/shared-tsserver/releases). Compare its byte count and SHA-256 with its entry in the same release's `latest.json`. Then unpack it into a directory on your PATH. This example uses `shared-tsserver-darwin-arm64.gz` and `$HOME/.local/bin`.

```sh
mkdir -p "$HOME/.local/bin"
tmp=$(mktemp "$HOME/.local/bin/.shared-tsserver.XXXXXX")
gzip -dc shared-tsserver-darwin-arm64.gz > "$tmp" && chmod 755 "$tmp" && mv "$tmp" "$HOME/.local/bin/shared-tsserver"
shared-tsserver version --json
```

The macOS files carry an ad-hoc signature, which is enough when a program unpacks them. A browser download can attach quarantine. Normal Gatekeeper distribution needs a Developer ID signature and [Apple notarization](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution), which these files do not have.

</details>

## Try it

shared-tsserver is made to be used by other programs, such as a review tool. They talk to it in JSON lines over a Unix socket. This example asks for the type of the same name in two commits.

Make a small repository with two commits:

```sh
mkdir demo && cd demo
git init -q && mkdir node_modules
echo '{ "files": ["src.ts"] }' > tsconfig.json
echo 'export const port = 8080;' > src.ts
git add . && git commit -qm 'Use a number'
echo 'export const port = "8080";' > src.ts
git commit -qam 'Use a string'
```

Save this as `hover.mjs` in the same folder:

```js
import { execFileSync } from 'node:child_process';
import net from 'node:net';
import { homedir } from 'node:os';
import readline from 'node:readline';

const git = (...args) => execFileSync('git', args, { encoding: 'utf8' }).trim();
const socket = net.connect(`${homedir()}/.shared-tsserver/run/server.sock`);
const replies = readline.createInterface({ input: socket })[Symbol.asyncIterator]();
let id = 0;
async function call(method, params) {
  socket.write(JSON.stringify({ jsonrpc: '2.0', id: String(++id), method, params }) + '\n');
  const { result, error } = JSON.parse((await replies.next()).value);
  if (error) throw new Error(JSON.stringify(error));
  return result;
}

await call('hello', { version: 1 });
for (const rev of ['HEAD~1', 'HEAD']) {
  const { viewId } = await call('openView', {
    gitDir: git('rev-parse', '--absolute-git-dir'),
    commit: git('rev-parse', rev),
    checkout: process.cwd(), // The donor.
  });
  const hover = await call('hover', {
    viewId, path: 'src.ts', config: 'tsconfig.json', position: { line: 0, character: 13 },
  });
  console.log(rev, hover.contents.value);
}
socket.end();
```

Start the server in one terminal:

```sh
shared-tsserver serve
```

Run the client in another:

~~~console
$ node hover.mjs
HEAD~1 ```typescript
const port: 8080
```

HEAD ```typescript
const port: "8080"
```

~~~

The server exits by itself 10 minutes after the last client leaves. A real client also starts the server when needed and checks who owns the socket. [Protocol v1](docs/protocol.md) lists those steps and every method.

## What is shared

| | Shared by all views | Separate for each view |
| --- | --- | --- |
| Process | One daemon per user | |
| Source text and syntax trees | Parsed and bound files, when path, content and parse settings match | Files that differ between commits |
| Git | Open object storage, for views of one repository | The commit's file tree |
| Packages | Parsed declaration files, by the same rule | The donor folder, and module resolution |
| Types | | Programs and type checkers |

A shared file stays in memory while at least one open view uses it. [Why the line is drawn there](docs/architecture.md#what-is-shared-and-what-is-not).

## Limits

- **Read only.** It answers hover, definition and references. It has no completion, diagnostics or editing.
- **One compiler version.** The TypeScript version is fixed in the executable. It does not use the `typescript` your project installs.
- **The donor must be installed.** It needs a real `node_modules` folder at its root, not a link to one. The server compares lockfiles; it cannot tell whether the installed files really match them. Keep the installation unchanged while a view is open.
- **References cover the projects you name**, up to 16. A search that did not cover them all, or was cut off, says `incomplete`. One request returns at most 25,000 locations.
- **Two requests run at once.** Further ones are refused with `MEMORY_LIMIT` so that the client can retry.
- **Memory has a soft limit**, 2,048 MiB by default. Above it, the server closes views that have been idle longest.
- **Large Git data is refused:** files over 16 MiB, more than 64 MiB of pack indexes in one object directory, and packed objects in a delta chain longer than 32.
- **No Windows.** There is no Windows release or supported socket.

## Documentation

- [Architecture](docs/architecture.md): how it works, and which file to read first
- [Protocol v1](docs/protocol.md): for writing a client
- [Development](docs/development.md): building, testing and updating TypeScript
- [Releasing](docs/releasing.md): for maintainers

## License

[Apache-2.0](LICENSE), with [TypeScript notices](NOTICE) and [dependency licenses](cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt). `shared-tsserver licenses` prints the dependency notices.
