# shared-tsserver

One local TypeScript language service that answers hover, definition and reference questions about many Git commits at once, without checking them out.

A *view* is one commit, opened read-only. It borrows installed packages from a *donor*, a checkout where you already ran an install.

<img src="https://raw.githubusercontent.com/selenehyun/shared-tsserver/main/docs/images/overview.svg" width="560" alt="Clients connect to one daemon per user. Inside it, the views of commit A and commit B each have their own types and use one parse cache. Source files come from Git objects, and installed packages come from the donor checkout chosen by each view.">

https://github.com/user-attachments/assets/fdc6cba1-218a-437f-b5e3-7df44be8c60a

**Why it exists.** Reviewing code means asking about types in commits you have not checked out. A language server usually works on a checkout. To compare commits, you would switch that checkout back and forth or keep one for each, and parse mostly identical files every time.

**How it works.** A client opens a view for each commit it asks about. All views live in one process, so a file with the same path and content in two commits is parsed once and used by both. Each view still works out its own types. [Architecture](https://github.com/selenehyun/shared-tsserver/blob/main/docs/architecture.md) follows a request from start to finish.

This project is independent of Microsoft. It builds on a pinned commit of the open-source [TypeScript](https://github.com/microsoft/TypeScript) compiler.

## Install

You need macOS or Linux on arm64 or x64. The npm package also needs Node.js 22 or later.

```sh
npm install -g shared-tsserver
shared-tsserver version --json
```

The package picks a native executable through an optional dependency and runs no install scripts. With pnpm, use version 0.1.1 or later. Yarn Plug'n'Play is not supported.

[Verdict](https://github.com/selenehyun/orca-verdict), a code review tool, can use the shared-tsserver on your PATH.

<details>
<summary>Install without npm</summary>

Download the file for your OS and CPU from the [releases page](https://github.com/selenehyun/shared-tsserver/releases). Compare its byte count and SHA-256 with its entry in the same release's `latest.json`. Then unpack it into a directory on your PATH. This example uses `shared-tsserver-darwin-arm64.gz` and assumes that `$HOME/.local/bin` is on your PATH.

```sh
mkdir -p "$HOME/.local/bin"
tmp=$(mktemp "$HOME/.local/bin/.shared-tsserver.XXXXXX")
gzip -dc shared-tsserver-darwin-arm64.gz > "$tmp" && chmod 755 "$tmp" && mv "$tmp" "$HOME/.local/bin/shared-tsserver"
shared-tsserver version --json
```

The macOS files carry an ad-hoc signature, which is enough when a program unpacks them. A browser download can attach quarantine. Normal Gatekeeper distribution needs a Developer ID signature and [Apple notarization](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution), which these files do not have.

</details>

## Try it

shared-tsserver is made to be used by other programs, such as a review tool. They talk to it in JSON lines over a Unix socket. This example asks for the type of the same name in two commits and prints:

```text
HEAD~1 const port: 8080
HEAD const port: "8080"
```

**1. Make a small repository with two commits.** Git needs your name and email to be set.

```sh
mkdir demo && cd demo
git init -q && mkdir node_modules
echo '{ "files": ["src.ts"] }' \
  > tsconfig.json
echo 'export const port = 8080;' \
  > src.ts
git add .
git commit -qm 'Use a number'
echo 'export const port = "8080";' \
  > src.ts
git commit -qam 'Use a string'
```

**2. Save the client** as `hover.mjs` in the `demo` folder.

<details>
<summary>hover.mjs</summary>

```js
import { execFileSync }
  from 'node:child_process';
import net from 'node:net';
import os from 'node:os';
import readline from 'node:readline';

const socket = net.connect(
  os.homedir() +
  '/.shared-tsserver/run/server.sock'
);
const lines = readline
  .createInterface({ input: socket })
  [Symbol.asyncIterator]();

let id = 0;
async function call(method, params) {
  id += 1;
  socket.write(JSON.stringify({
    jsonrpc: '2.0',
    id: String(id),
    method,
    params,
  }) + '\n');
  const next = await lines.next();
  const res = JSON.parse(next.value);
  if (res.error) {
    const { message } = res.error;
    throw new Error(message);
  }
  return res.result;
}

function git(...args) {
  const encoding = 'utf8';
  return execFileSync(
    'git', args, { encoding }
  ).trim();
}
const gitDir = git(
  'rev-parse', '--absolute-git-dir'
);

await call('hello', { version: 1 });
const donor = process.cwd();
const revs = ['HEAD~1', 'HEAD'];
for (const rev of revs) {
  const view = await call(
    'openView',
    {
      gitDir,
      commit: git('rev-parse', rev),
      checkout: donor,
    }
  );
  const hover = await call('hover', {
    viewId: view.viewId,
    path: 'src.ts',
    config: 'tsconfig.json',
    // The name "port":
    position: {
      line: 0,
      character: 13,
    },
  });
  // Skip the Markdown code fence.
  const text = hover.contents.value;
  const type = text.split('\n')[1];
  console.log(rev, type);
}
socket.end();
```

</details>

**3. Start the server.**

```sh
shared-tsserver serve
```

**4. Run the client** in a second terminal, also in the `demo` folder.

```sh
node hover.mjs
```

The server exits by itself about 10 minutes after the last client leaves. A real client also starts the server when needed and checks who owns the socket. [Protocol v1](https://github.com/selenehyun/shared-tsserver/blob/main/docs/protocol.md) lists those steps and every method.

## What is shared

| | Can be shared | Separate for each view |
| --- | --- | --- |
| Process | One daemon per user | |
| Syntax trees | Parsed files, when path, content and parse settings match | Files where these differ |
| Git | Open object storage, for views of one repository | The commit's file tree |
| Packages | Parsed package files, by the same rule | Choice of donor, and module resolution |
| Types | | Programs and type checkers |

Parsed files are shared across repositories too, and stay in the cache while a view uses them. [Why the line is drawn there](https://github.com/selenehyun/shared-tsserver/blob/main/docs/architecture.md#what-is-shared-and-what-is-not).

## Limits

- **Read only.** It answers hover, definition and references. It has no completion, diagnostics or editing.
- **One compiler version.** The TypeScript version is fixed in the executable. It does not use the `typescript` your project installs.
- **The donor must be installed.** It needs a real `node_modules` folder at its root, not a link to one. The server compares lockfiles; it cannot tell whether the installed files really match them. Keep the installation unchanged while a view is open.
- **A references search covers up to 16 projects you name** and returns at most 25,000 locations.
- **Two requests are handled at once**, counting each question and each opening of a view. Further ones are refused with `MEMORY_LIMIT` so that the client can retry.
- **Memory has a soft limit**, 2,048 MiB by default. Above it, the server closes idle views, starting with the one unused for longest. If that is not enough, the request fails and its own view may close too.
- **Large Git data is refused:** files over 16 MiB, more than 64 MiB of pack indexes in one object directory, and packed objects with more than 32 objects in their delta chain.
- **No Windows.** There is no Windows release or supported socket.

## Documentation

- [Architecture](https://github.com/selenehyun/shared-tsserver/blob/main/docs/architecture.md): how it works, and which file to read first
- [Protocol v1](https://github.com/selenehyun/shared-tsserver/blob/main/docs/protocol.md): for writing a client
- [Development](https://github.com/selenehyun/shared-tsserver/blob/main/docs/development.md): building, testing and updating TypeScript
- [Releasing](https://github.com/selenehyun/shared-tsserver/blob/main/docs/releasing.md): for maintainers

## License

[Apache-2.0](https://github.com/selenehyun/shared-tsserver/blob/main/LICENSE), with [TypeScript notices](https://github.com/selenehyun/shared-tsserver/blob/main/NOTICE) and [dependency licenses](https://github.com/selenehyun/shared-tsserver/blob/main/cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt). `shared-tsserver licenses` prints the dependency notices.
