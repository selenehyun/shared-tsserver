# Shared TypeScript server protocol v1

On macOS and Linux, clients launch the absolute path to the trusted binary with `serve`. The server uses `$HOME/.shared-tsserver/run/server.sock`. A client first tries to connect. If unavailable, it starts the binary with detached standard streams and retries for up to 10 seconds. Concurrent starts elect one server via an OS lock, even when clients launch copies from different installation paths. The command `version --json` prints the release version, protocol number, and bundled compiler version without listening on the socket. The socket directory is private to the user. Both peers must verify that the socket peer has their effective user ID using the OS peer-credential API. Clients must verify the socket owner and private directory before connecting. `serve` reports startup failures on stderr. Windows transport is outside v1.

The stream carries UTF-8 JSON-RPC 2.0, one object per line, up to 1 MiB per request. Use nonempty string IDs of at most 128 bytes, unique among in-flight requests. A connection can have 24 requests in flight, and the server accepts 32 connections. Responses can arrive out of order. On each connection first send `hello` with `{"version":1}`, which returns `{"version":1}`. A protocol mismatch produces the JSON-RPC error `-32602` before any view can open. Send a valid hello within five seconds of connecting. Clients must treat the handshake as authoritative, including when the executable on disk is newer than the running process. EOF means the connection and its view handles have ended. Reconnect and open fresh views. No request can shut down the service. The server exits after 10 minutes without a client that completed hello. If the socket disappears or closes during hello, retry the connect/start/hello sequence. A valid incompatible reply means the running daemon must be left alone.

| Method | Parameters | Result |
| --- | --- | --- |
| `openView` | `{"gitDir":"/abs/path/.git","commit":"full lowercase object ID","checkout":"/abs/package-donor"}`, plus optional `alternate`, `allowPackagesDiffer` | `{"viewId":"opaque","packagesDiffer":false}` |
| `closeView` | `{"viewId":"opaque"}` | `null` |
| `hover` | `{"viewId":"opaque","path":"src/file.ts","position":{"line":0,"character":0},"config":"tsconfig.json"}` (optional `config`) | LSP `Hover` or `null` |
| `definition` | Same as `hover` | LSP `Location[]` or `LocationLink[]`, or `null` |
| `references` | Same as `hover`, plus optional `projects`, `includeDeclaration`, `pageSize`, `limit`, `cursor` | `{"items":[...],"nextCursor":null,"truncated":false,"incomplete":false,"projects":[]}`, with LSP `Location` items |
| `packageVersion` | `{"viewId":"opaque","path":"node_modules/name/package.json","position":{"line":0,"character":0}}` (`position` is required but unused) | `{"name":"name","version":"1.2.3"}` |
| `$/cancelRequest` | `{"id":"request to cancel"}` | Notification without response |

`gitDir` is the actual per-worktree Git directory, as given by `git rev-parse --absolute-git-dir`. A full SHA-1 names a commit, and files are read from its tree. `checkout` supplies installed packages and workspace links. The server checks the commit and donor lockfiles for matching names and bytes. A matched lockfile establishes the intended dependency versions. The donor must already have installed packages. A changed installation should be opened as a fresh view.

Paths in requests are slash-separated Git paths relative to the commit root. Lines are zero-based and characters count UTF-16 code units, as in LSP. Result URIs under the view are `file:///__tsd__/root/<percent-encoded-path>`. Strip the prefix and URI-decode each segment to navigate in the view named by the request. Paths beginning with a `node_modules` segment at any depth identify dependencies in the lending checkout. The bundled TypeScript libraries use their upstream virtual URIs. Handle those as external to the review.

An optional `config` selects an exact committed JSON configuration for hover or definition. The server checks the path and membership of the requested file in that project. A named project has its own compiler program even when another configuration includes the same file. Without `config`, the language server selects the project as before. When normal module resolution fails, a workspace package can resolve to a declared member’s source file in the view’s commit. The search uses committed workspace manifests and ordinary committed source files.

An `openView` request can explicitly name a second Git object directory using `alternate`. The server never reads a Git alternates file. `allowPackagesDiffer` permits a view with a different dependency lock and then returns `packagesDiffer: true`; the client must surface this uncertainty. Committed source is still read only through the view’s Git tree.

A named `references` request searches its `config` and up to 15 further committed `projects`. The reply names the configurations searched. Locations are deduplicated and sorted by path and start position before paging. A bounded or unverifiable search returns `incomplete: true`. If the named projects could not all be searched, `items` is empty and `truncated` is absent. `packageVersion` reads the name and version of a manifest below the view’s installed packages for an uncertainty notice.

`references` defaults to excluding the declaration, 100 locations per page and 2,000 locations total. Page size is 1–200 and total limit is 1–25,000. Send the same view, path, position, and options with each opaque cursor. `nextCursor:null` marks the last page. `truncated:true` means more locations existed than the requested total limit. The TypeScript search runs once before the first page. Paging bounds the size of results retained for a client. A new references search on the same view replaces the previous cursor. Idle cursors can expire. There is no standard LSP references paging contract.

Cancel the request with standard LSP-style `$/cancelRequest`. The original request can still complete if the cancellation arrives after the response. View IDs are connection-local. Closing or losing the connection releases its views. The daemon may evict inactive views under memory pressure. A later request for an evicted view reports `STOPPED` and can open a new view.

| JSON-RPC code | `error.data.reason` | Meaning |
| --- | --- | --- |
| -32001 | `NOT_READY` | The committed tree or installed packages are unavailable, the server cannot open the view, or it cannot answer in it. One cause is a file outside the project named by `config`. |
| -32002 | `MEMORY_LIMIT` | The server declined work: it is over its memory limit, or two requests are already running. Retry shortly. |
| -32003 | `PACKAGES_DIFFER` | The donor and commit lockfiles differ. |
| -32004 | `STOPPED` | The view or cursor no longer exists. |
| -32800 | `CANCELLED` | The request was cancelled. |

JSON-RPC standard errors cover invalid arguments and unknown methods. A successful `null` hover or definition means the compiler found no answer.
