# Architecture

This page explains how shared-tsserver works, from the first connection to the last. It assumes that you use TypeScript, but not that you know the inside of a compiler. The first half follows one request. The second half explains the choices behind it.

- [The idea](#the-idea)
- [The life of a request](#the-life-of-a-request)
- [Reading a commit without checking it out](#reading-a-commit-without-checking-it-out)
- [What is shared, and what is not](#what-is-shared-and-what-is-not)
- [Many requests at once](#many-requests-at-once)
- [Memory](#memory)
- [Starting, versions and stopping](#starting-versions-and-stopping)
- [Building on a pinned TypeScript](#building-on-a-pinned-typescript)
- [What it does not do](#what-it-does-not-do)
- [Code map](#code-map)

## The idea

An editor's language server and shared-tsserver solve different problems.

| | In an editor | In a review |
| --- | --- | --- |
| Source | One working tree | Many commits |
| Does it change? | With every key press | A commit never does |
| Questions | Completion, errors, renames, types and more | What is this, where is it defined, who uses it |

An editor's server is built around change. A commit does not change, but a review can touch many of them, and neighbouring commits are almost the same. So the work worth saving is different: parsing the same file again for every commit.

That is why there is **one process per user**. Syntax trees are structures in memory that point to each other. Views in one process can use the same tree directly. Separate processes would each have to build their own.

Four words appear throughout:

- **Client**: a program that asks questions, connected over a Unix socket.
- **Daemon**: the one running `shared-tsserver serve` process.
- **View**: one commit opened by one client. Every question names a view.
- **Donor**: a checkout with packages already installed. A view borrows its `node_modules`.

## The life of a request

```mermaid
sequenceDiagram
  participant C as Client
  participant D as Daemon
  participant V as View
  participant P as Parse cache
  C->>D: hello
  D-->>C: protocol version
  C->>D: openView (Git directory, commit, donor)
  D->>V: list the commit's files, compare lockfiles
  D-->>C: viewId, packagesDiffer
  C->>D: first hover (viewId)
  D->>V: hover
  loop for each file, following imports
    V->>P: get the file
    P-->>V: reused, or parsed now
  end
  V->>V: create a checker
  V-->>D: answer
  D-->>C: hover
  C->>D: next hover (viewId)
  D->>V: hover
  V-->>D: answer, from the same program
  D-->>C: hover
  C->>D: closeView
  Note over D,V: Running requests finish first
  D->>V: release
  V->>P: release this view's files
  Note over C,D: Still connected
  C->>D: disconnect
  Note over D: No client for about 10 minutes: exit
```

**1. Connect.** The client opens `~/.shared-tsserver/run/server.sock` and sends `hello` with the protocol version. If no server answers, the client starts one and tries again. The daemon accepts only connections from its own user.

**2. Open a view.** The client names a Git directory, a commit and a donor. The daemon reads the commit's tree, which is the list of file names and object IDs. It compares lockfiles with the donor and starts a TypeScript language service for this view, inside the same process. It reads no source file and no `tsconfig.json` yet.

**3. First hover.** This is the expensive step. The view reads the `tsconfig.json` named in the request, finds the project's files, and follows their imports. Each file comes from the parse cache or is parsed now. The result is a *program*: all files of the project and how their imports connect. Then a type *checker* works out the answer.

If the request names no `config`, the language service chooses the project itself, as it does in an editor.

**4. Next hover.** The program is ready, and the checker remembers types it has already worked out. TypeScript drops a checker that has been idle for 30 seconds. The hover after that creates a new checker for the same program, without loading the project again.

**5. Close.** `closeView` ends the view at once. Its program, donor and file tree are released after any running request has finished. Closing the connection closes all of its views. A file leaves the parse cache when no view uses it any more. When you step through commits, open the next view and ask it something before you close the previous one. Otherwise there is nothing left to share.

**6. Idle exit.** The daemon exits after about 10 minutes with no client that has completed `hello`. Closing views does not start this clock. A connected client keeps the daemon running.

To give a sense of scale, here is one run on the public [Vite](https://github.com/vitejs/vite) repository, on an Apple silicon Mac with 32 GiB. It opened 20 recent commits one after another with the same donor, and asked for a hover in each:

| Step | Time |
| --- | --- |
| Open a view | about 5 ms (median of 22) |
| First hover | about 105 ms in the first view, 36 to 96 ms in the other 19 |
| Later hovers | about 0.1 ms (median of 160) |

This was a single run of a build slightly older than 0.1.1 (`fc37498`), so treat the numbers as rough. They depend on the project and the machine.

## Reading a commit without checking it out

TypeScript reads files through a file system interface. shared-tsserver gives each view its own implementation, [`viewFS`](../cmd/shared-tsserver/viewfs.go). To the compiler, every view looks like a normal project folder at `/__tsd__/root`. That folder does not exist on disk.

```mermaid
flowchart TD
  ask["Compiler asks for<br/>a project path"] --> nm{"Is node_modules<br/>in the path?"}
  nm -->|no| tree["Look it up in the commit's tree"]
  tree --> blob[("Read the Git object")]
  nm -->|yes| donor["Look it up in the donor"]
  donor --> link{"Is it a link?"}
  link -->|no| disk[("Read the installed file")]
  link -->|yes, follow it| nm
```

**Source comes from Git objects.** The server reads `.git/objects` directly, both loose objects and packs, with the [go-git](https://github.com/go-git/go-git) library. It does not run `git`, and it never writes to the repository or the donor. The donor's own source files are ignored, so uncommitted changes there cannot affect an answer.

**Packages come from the donor.** A path under `node_modules` is looked up in the donor first. Some entries there are links, and where a link leads decides where the file comes from:

- To another place under `node_modules`, as pnpm does: the file still comes from the donor.
- To an ordinary project folder, as in a monorepo where `node_modules/@app/ui` leads to `packages/ui`: the file comes from the commit. Following the link on disk would give the donor's version of it.

**Workspace packages that are not built.** This is a separate step, for when TypeScript cannot find an import. A package's `exports` may point to `dist/`, which is not committed. The server then looks for a workspace package of that name in the commit and tries the usual source files, such as `src/index.ts`. This is in [`workspace.go`](../cmd/shared-tsserver/workspace.go).

**When the lockfiles differ.** On opening, the server compares the lockfiles at the root of the commit and the donor, byte by byte. It recognizes those of npm, pnpm, Yarn and Bun.

- If they match, the donor was meant to hold the versions this commit needs.
- If they differ, `openView` fails with `PACKAGES_DIFFER`. A client can ask again with `allowPackagesDiffer`. The view then opens and the reply says `packagesDiffer: true`, so the client can warn that types from packages may be wrong.
- If neither side has one, the view opens, and nothing tells which versions were meant.

The comparison is about lockfiles only. The server does not check that the installed files match them.

## What is shared, and what is not

Take two commits that differ only in `src.ts`, opened with the same donor:

```mermaid
flowchart LR
  subgraph A [View of commit A]
    ca[Checker A] --> pa[Program A]
  end
  subgraph S [Parse cache]
    sa["src.ts from A"]
    same["same.ts"]
    lib["lib.*.d.ts and packages"]
    sb["src.ts from B"]
  end
  subgraph B [View of commit B]
    pb[Program B]
    cb[Checker B] --> pb
  end
  pa --> sa
  pa --> same
  pa --> lib
  pb --> same
  pb --> lib
  pb --> sb
```

TypeScript handles a file in stages, and the line between shared and separate follows them:

1. **Parsing** turns text into a syntax tree. **Binding** finds the names declared in the file. Both depend only on the file itself and a few settings.
2. **Module resolution** decides which file `import 'x'` means. It depends on the commit's files, its `tsconfig.json` and the donor's packages.
3. **Checking** works out types. It depends on every file the program can reach.

Stage 1 gives the same result wherever the file and those settings are the same, so it is **shared**. Stages 2 and 3 can give a different result even for an unchanged file: if `src.ts` changes a type, an unchanged file that imports it has different types too. So they are **separate**.

The parse cache is TypeScript's own. All views are given the same one. Its key is the file's path, a hash of its content, its kind (such as TS or TSX), and two settings that decide whether the file counts as a module. Every view uses the same virtual root, so an unchanged file has the same path in each commit, and even in another repository. If the rest of the key matches too, the tree is reused. TypeScript's `lib.*.d.ts` files are built into the executable and shared the same way.

The key holds a hash instead of the content itself. So before the compiler sees a file, the server compares the whole text with the text already known for that hash. If they ever differed, that view would stop answering instead of using the wrong tree. The same step keeps one copy of equal text in memory, whatever its path.

Two more things are shared or kept apart:

- **Git storage** is shared by views of the same repository, as long as its list of pack files is the same. If Git has repacked since, a new view gets new storage, and older views keep theirs while they can read from it.
- **Each `tsconfig.json` named in a request** gets its own program inside its view. One view can load up to 16 over its lifetime.

## Many requests at once

Replies can arrive out of order, so each request has an ID.

- **The daemon takes two requests at a time**, counting `openView`, `hover`, `definition`, `references` and `packageVersion`. A third is not queued. It fails at once with `MEMORY_LIMIT`, and the client should retry shortly. This keeps the number of programs being built, and their memory, small.
- **One request runs at a time in each view.** If both requests are for the same view, the second waits, and still counts as one of the two.
- **Cancelling** with `$/cancelRequest` stops a waiting request, or tells TypeScript to stop working on it. A disconnect cancels everything that client asked.
- **Closing a view in use** is safe. The view disappears at once, and what it holds is released after its last running request ends.

`references` can return many results. The search runs once, and the daemon keeps the rest of the list while the client asks for pages. After a minute without a new page, the client has to search again.

## Memory

The daemon has a soft limit of 2,048 MiB. Set `SHARED_TSSERVER_MEMORY_MIB` before starting it to change that; the minimum is 128. The limit covers memory held by the Go runtime, and it is also given to Go's garbage collector.

The daemon checks its memory when it opens a view or answers a question, and once a second. When it is over the limit, it:

1. collects garbage and returns free memory to the system,
2. if that is not enough, closes the view that has been idle longest, and repeats while still over the limit,
3. refuses the request with `MEMORY_LIMIT` if no idle view is left to close.

If there is still no room after a `hover`, `definition` or `references` has run, the view it asked is closed too.

A later question to a closed view gets `STOPPED`. The client opens the view again. Nothing is lost, because a view holds only what can be read again.

## Starting, versions and stopping

**Several clients start at once.** Each may launch its own copy of the server. The first to lock `~/.shared-tsserver/run/server.lock` becomes the daemon. The others exit with an error, and their clients connect to the winner by retrying. The operating system releases the lock when the process ends, even after a crash, and the next server replaces the leftover socket.

**The version does not match.** `hello` carries the protocol version. If the daemon does not speak it, the client gets an error before it can open a view. The client should then leave the daemon alone, because other clients may be using it.

The reply names the protocol, not the release. After an upgrade, an older daemon that speaks the same protocol keeps answering until it exits.

**Stopping.** The 10 minutes start when the daemon starts, or when the last client that completed `hello` disconnects. Such a client keeps the daemon alive even if it asks nothing. Other connections do not count. No request can stop the daemon, since one client could then stop it for all.

If a client connects just as the daemon exits, the connection closes. It retries the same steps as on a first start.

## Building on a pinned TypeScript

The compiler is TypeScript's Go code. shared-tsserver does not translate or reimplement it. It is a small Go program that calls the compiler's internal packages directly.

- **The pin.** [`upstream.pin`](../upstream.pin) holds one TypeScript commit. The build script fetches exactly that commit and stops if Git shows an edit in the compiler files it builds from. Every build uses the same compiler, whatever version your project installs.
- **Internal packages.** Go lets a package under `internal/` be used only from inside its parent module path. This repository's module is named `github.com/microsoft/TypeScript/tsc/shared-tsserver` for that reason. The name does not mean that it is part of TypeScript.
- **The resolver hook.** Two TypeScript files get a small change, so that a view can add the workspace lookup described above. Go's `-overlay` option swaps them in during the build, and the downloaded source stays as it was. If TypeScript changes the lines the hook relies on, the build stops.
- **go-git.** A copy of the library gets limits on object size and on the length of a delta chain.

Using internal packages has a price: they can change at any time. So the pin moves only after five of TypeScript's own test suites succeed with and without our changes, and with the same results. [Development](development.md) has a picture of the build and the details of that check.

## What it does not do

- **Edits.** There is no completion, error list, rename or unsaved text.
- **Installing packages.** Without a donor that has `node_modules` at its root, a view does not open. Yarn Plug'n'Play has no such folder.
- **Packages outside the donor.** Packages must be inside the donor folder or the commit.
- **Noticing a new install.** If the donor's packages change while a view is open, its answers can mix old and new. Open a new view.
- **Your TypeScript version.** Answers come from the pinned compiler and can differ from what your project's own version says.
- **Saving anything.** The parse cache is only in memory. A new daemon starts empty.
- **Very large Git data.** A source file over 16 MiB cannot be read. If the compiler needs one, that view stops answering and returns `NOT_READY`. Commits with more than 500,000 tree entries do not open. The [README](../README.md#limits) lists the other limits.
- **Submodules and SHA-256 repositories.** Files inside a submodule are not visible. Commit IDs must be SHA-1.
- **Windows.** The socket and its owner checks exist for macOS and Linux only.

## Code map

Everything is in [`cmd/shared-tsserver`](../cmd/shared-tsserver). Read in this order:

| File | What is in it | Start at |
| --- | --- | --- |
| [`main.go`](../cmd/shared-tsserver/main.go) | Socket, requests, views, memory, idle exit | `client`, then `handle`, `open` and `ask` |
| [`viewfs.go`](../cmd/shared-tsserver/viewfs.go) | The file system a view shows the compiler | `resolve` and `checkPackages` |
| [`git.go`](../cmd/shared-tsserver/git.go) | Reading commits and files from Git objects | `tree` and `read` |
| [`engine.go`](../cmd/shared-tsserver/engine.go) | Starting TypeScript and asking it questions | `startEngine` and `named` |
| [`workspace.go`](../cmd/shared-tsserver/workspace.go) | Finding workspace packages in the commit | `ResolveModuleName` |
| [`disk_unix.go`](../cmd/shared-tsserver/disk_unix.go) | Lock file, owner checks, opening files | `lockFile` |
| [`service_test.go`](../cmd/shared-tsserver/service_test.go) | Two commits opened together, end to end | `TestViewsReadCommitAndKeepResolutionLocal` |

In the TypeScript source, which the build puts in `.tooling/upstream`, start with `tsc/internal/project/parsecache.go`. It is short, and it is where sharing happens.

To write a client, read the [protocol](protocol.md) next.
