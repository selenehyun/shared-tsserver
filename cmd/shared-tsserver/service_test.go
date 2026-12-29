//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/microsoft/TypeScript/tsc/internal/tspath"
	"github.com/zeebo/xxh3"
)

func TestViewsReadCommitAndKeepResolutionLocal(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.org", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.org")
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	write := func(name, text string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("package-lock.json", "{\"padding\":\""+strings.Repeat("x", 800_000)+"\"}\n")
	write("src.ts", "import { value } from 'alias';\nexport const answer = value;\n")
	write("alpha.ts", "export const value = 'alpha' as const;\n")
	write("beta.ts", "export const value = 'beta' as const;\n")
	cfg := func(to string) {
		write("tsconfig.json", `{"compilerOptions":{"paths":{"alias":["./`+to+`.ts"]}},"files":["src.ts"]}`)
	}
	cfg("alpha")
	write("alternate.json", `{"compilerOptions":{"paths":{"alias":["./beta.ts"]}},"files":["src.ts"]}`)
	write("other.json", `{"files":["beta.ts"]}`)
	git("add", "--", "src.ts", "alpha.ts", "beta.ts", "tsconfig.json", "alternate.json", "other.json", "package-lock.json")
	write("package.json", `{"workspaces":{"packages":["packages/*","!packages/fixture"]}}`)
	write("workspace.json", `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler"},"files":["workspace.ts"]}`)
	write("workspace.ts", "import { render } from '@example/unbuilt';\n"+
		"import { built } from '@example/built';\n"+
		"interface Props { label: string }; declare const props: Props;\n"+
		"const { label } = props;\nrender(label); built;\n"+
		"declare const other: Props[]; declare const flag: boolean;\n"+
		"const items = flag ? [{ label: 'local' }] : other;\n"+
		"items.map((item) => item.label);\n"+
		"label.replace('a', 'b');\n")
	write("packages/unbuilt/package.json", `{"name":"@example/unbuilt","exports":"./lib/index.js"}`)
	write("packages/unbuilt/src/index.ts", "export { render } from './render';")
	write("packages/unbuilt/src/render.ts", "export function render(label: string): number { return label.length; }")
	write("packages/fixture/package.json", `{"name":"@example/unbuilt"}`)
	write("packages/fixture/src/index.ts", "export const render = false;")
	write("packages/built/package.json", `{"name":"@example/built"}`)
	write("packages/built/src/index.ts", "export const built = 'source';")
	git("add", "--", "package.json", "workspace.json", "workspace.ts", "packages")
	git("commit", "-qm", "alpha")
	alpha := git("rev-parse", "HEAD")
	cfg("beta")
	git("add", "--", "tsconfig.json")
	git("commit", "-qm", "beta")
	beta := git("rev-parse", "HEAD")
	git("gc", "--quiet")
	write("node_modules/dep/index.d.ts", "export const value: 'installed';")
	write("node_modules/@example/built/index.d.ts", "export const built: 'installed';")
	write("packages/unbuilt/src/render.ts", "export const render = 'working tree';")
	write("src.ts", "throw 'working tree must never be read';")
	write("alpha.ts", "export const value = 'donor source' as const;\n")
	if err := os.Symlink("../alpha.ts", filepath.Join(dir, "node_modules", "workspace.ts")); err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "index.d.ts"), []byte("export const secret: true;"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(dir, "node_modules", "outside-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "node_modules", "outside.ts")); err != nil {
		t.Fatal(err)
	}
	d := newDaemon(1<<30, 0)
	c := &client{}
	ctx := t.Context()
	open := func(sha string) string {
		t.Helper()
		arg, _ := json.Marshal(jsonMap{"gitDir": filepath.Join(dir, ".git"), "commit": sha, "checkout": dir})
		result, err := d.open(ctx, c, arg)
		if err != nil {
			t.Fatal(err)
		}
		id := result.(jsonMap)["viewId"].(string)
		t.Cleanup(func() { d.drop(c, id) })
		return id
	}
	a, b := open(alpha), open(beta)
	t.Run("open a new packed commit while old views are live", func(t *testing.T) {
		write("fresh.ts", "export const packed = 'new';")
		git("add", "--", "fresh.ts")
		git("commit", "-qm", "New packed commit")
		git("repack", "-adq")
		fresh := open(git("rev-parse", "HEAD"))
		if got, ok := d.views[fresh].fs.read("fresh.ts"); !ok || got != "export const packed = 'new';" {
			t.Fatalf("new packed file: %q", got)
		}
		if got, ok := d.views[a].fs.read("alpha.ts"); !ok || !strings.Contains(got, "'alpha'") {
			t.Fatalf("old packed file: %q", got)
		}
	})

	t.Run("only an explicitly named object lender is read", func(t *testing.T) {
		bare := t.TempDir()
		cmd := exec.Command("git", "init", "--bare", "--quiet", bare)
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("init bare: %v %s", err, data)
		}
		if err := os.WriteFile(filepath.Join(bare, "objects", "info", "alternates"),
			[]byte(filepath.Join(dir, ".git", "objects")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		parameters := jsonMap{"gitDir": bare, "commit": alpha, "checkout": dir}
		packed, _ := json.Marshal(parameters)
		if got, err := d.open(ctx, c, packed); err != notReady {
			t.Fatalf("unnamed lender unexpectedly read: %v %v", got, err)
		}
		parameters["alternate"] = filepath.Join(dir, ".git", "objects")
		packed, _ = json.Marshal(parameters)
		got, err := d.open(ctx, c, packed)
		if err != nil {
			t.Fatal(err)
		}
		id := got.(jsonMap)["viewId"].(string)
		defer d.drop(c, id)
		query, _ := json.Marshal(query{ViewID: id, Config: "tsconfig.json", Path: "src.ts",
			Position: &point{Line: 1, Character: 23}})
		definition, err := d.ask(ctx, c, "definition", query)
		if err != nil || !strings.Contains(string(definition.(json.RawMessage)), "/alpha.ts") {
			t.Fatalf("borrowed definition: %v %v", definition, err)
		}
	})
	t.Run("workspace resolution and local bindings", func(t *testing.T) {
		for _, check := range []struct {
			method       string
			line, column int
			want         string
		}{
			{"hover", 4, 2, "render(label: string): number"},
			{"definition", 4, 2, "/packages/unbuilt/src/render.ts"},
			{"hover", 4, 16, "installed"},
			{"definition", 3, 9, `"start":{"line":2,"character":18}`},
			{"definition", 7, 27, `"start":{"line":2,"character":18}`},
			{"hover", 8, 8, "(+3 overloads)"},
		} {
			arg, _ := json.Marshal(query{ViewID: a, Config: "workspace.json", Path: "workspace.ts",
				Position: &point{Line: check.line, Character: check.column}})
			got, err := d.ask(ctx, c, check.method, arg)
			if err != nil || !strings.Contains(string(got.(json.RawMessage)), check.want) {
				t.Fatalf("%s at %d:%d: %s %v, want %q", check.method, check.line, check.column, got, err, check.want)
			}
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		for i, check := range []struct{ id, want string }{{a, "alpha"}, {b, "beta"}, {a, "alpha"}} {
			t.Run(check.want+string(rune('0'+i)), func(t *testing.T) {
				t.Parallel()
				arg, _ := json.Marshal(query{ViewID: check.id, Path: "src.ts", Position: &point{Line: 1, Character: 13}})
				result, err := d.ask(t.Context(), c, "hover", arg)
				if err != nil || !strings.Contains(string(result.(json.RawMessage)), check.want) {
					t.Fatalf("hover %s: %v %v", check.want, result, err)
				}
			})
		}
	})
	for _, check := range []struct{ id, want string }{{a, "alpha"}, {b, "beta"}} {
		arg, _ := json.Marshal(query{ViewID: check.id, Path: "src.ts", Position: &point{Line: 1, Character: 13}})
		result, err := d.ask(ctx, c, "hover", arg)
		if err != nil || !strings.Contains(string(result.(json.RawMessage)), check.want) {
			t.Fatalf("hover %s: %v %v", check.want, result, err)
		}
	}
	// Alternating configs in the same view must use their own programs.
	for _, check := range []struct{ config, expected string }{
		{"alternate.json", "beta"}, {"tsconfig.json", "alpha"}, {"alternate.json", "beta"},
	} {
		for _, method := range []string{"hover", "definition"} {
			arg, _ := json.Marshal(query{ViewID: a, Config: check.config, Path: "src.ts", Position: &point{Line: 1, Character: 23}})
			got, err := d.ask(ctx, c, method, arg)
			if err != nil || !strings.Contains(string(got.(json.RawMessage)), check.expected) {
				t.Fatalf("named %s %s: %s %v", method, check.config, got, err)
			}
		}
	}
	for _, check := range []struct {
		config string
		want   *rpcError
	}{{"../tsconfig.json", invalidArgs}, {"missing.json", invalidArgs}, {"other.json", notReady}} {
		arg, _ := json.Marshal(query{ViewID: a, Config: check.config, Path: "src.ts", Position: &point{Line: 1, Character: 23}})
		if got, err := d.ask(ctx, c, "hover", arg); err != check.want {
			t.Fatalf("named config %s: %v %v", check.config, got, err)
		}
	}

	if got, ok := d.views[a].fs.read("node_modules/workspace.ts"); !ok || !strings.Contains(got, "'alpha'") {
		t.Fatalf("workspace link: %q", got)
	}
	if _, ok := d.views[a].fs.read("node_modules/outside-dir/index.d.ts"); ok {
		t.Fatal("followed a package ancestor outside the donor")
	}
	externalName := tspath.RootedFilePathFromAbsolute(mount + "/node_modules/outside-dir/index.d.ts")
	if d.views[a].fs.FileExists(externalName) {
		t.Fatal("probed a package ancestor outside the donor")
	}

	if _, ok := d.views[a].fs.read("node_modules/outside.ts"); ok {
		t.Fatal("read outside package donor")
	}
	if _, ok := d.views[a].fs.read("node_modules/../alpha.ts"); ok {
		t.Fatal("accepted traversal")
	}
	write("package-lock.json", "different\n")
	arg, _ := json.Marshal(jsonMap{"gitDir": filepath.Join(dir, ".git"), "commit": beta, "checkout": dir})
	if _, err := d.open(context.Background(), c, arg); err != packagesDiffer {
		t.Fatalf("lockfile result: %v", err)
	}
}

func TestCacheChecksExactBytes(t *testing.T) {
	hash := xxh3.HashString128("same")
	guard := &contentGuard{entries: map[xxh3.Uint128]contentEntry{}}
	a := &viewFS{guard: guard, seen: map[xxh3.Uint128]struct{}{}}
	b := &viewFS{guard: guard, seen: map[xxh3.Uint128]struct{}{}}
	if s, ok := a.canonical(hash, "same"); !ok || s != "same" {
		t.Fatal("initial content rejected")
	}
	if s, ok := b.canonical(hash, "same"); !ok || s != "same" {
		t.Fatal("equal content rejected")
	}
	if _, ok := b.canonical(hash, "different"); ok || !b.collision.Load() {
		t.Fatal("different content passed the equality guard")
	}
}

func TestLockRejectsUnsafeExistingFile(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "server.lock")
	if err := os.WriteFile(name, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if lock, err := lockFile(dir); err == nil {
		lock.Close()
		t.Fatal("accepted a lock accessible to other users")
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(name, 0600); err != nil {
		t.Fatal(err)
	}
	if lock, err := lockFile(dir); err == nil {
		lock.Close()
		t.Fatal("accepted a FIFO as lock")
	}
}

func TestCompileAdmissionRefusesBeforeOpening(t *testing.T) {
	d := newDaemon(1<<30, 0)
	d.compiles <- struct{}{}
	d.compiles <- struct{}{}
	_, err := d.handle(t.Context(), &client{}, request{Method: "openView"})
	if err != memoryLimit {
		t.Fatalf("saturated daemon returned %v", err)
	}
}

func testListener(t *testing.T) *net.UnixListener {
	t.Helper()
	// Keep the path short enough for the macOS Unix socket address.
	dir, err := os.MkdirTemp("", "tsd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestHandshakeDeadline(t *testing.T) {
	listener := testListener(t)
	d := newDaemon(1<<30, time.Hour)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.AcceptUnix()
		if err == nil {
			d.client(conn)
		}
	}()
	conn, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout + time.Second))
	var b [1]byte
	if _, err := conn.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("connection without hello: %v", err)
	}
	<-done
}

func TestIdleExitWithIncomingConnections(t *testing.T) {
	listener := testListener(t)
	d := newDaemon(1<<30, 60*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- d.accept(listener, 5*time.Millisecond) }()
	for deadline := time.After(time.Second); ; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-deadline:
			t.Fatal("incoming connections kept idle server alive")
		default:
			if conn, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr)); err == nil {
				conn.Close()
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestGitObjectAndTreeBudgets(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.org", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.org")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "big.ts"), make([]byte, maxFile+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "small.ts"), []byte("import { big } from './big'; export const answer = big;"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{"files":["small.ts"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "node_modules"), 0700); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "big.ts", "small.ts", "tsconfig.json")
	git("commit", "-qm", "Fixture")
	big := plumbing.NewHash(git("rev-parse", "HEAD:big.ts"))
	tree := plumbing.NewHash(git("rev-parse", "HEAD^{tree}"))
	for _, state := range []string{"loose", "packed"} {
		t.Run(state, func(t *testing.T) {
			g, err := newGitObjects(filepath.Join(dir, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			defer g.close()
			if _, err := g.store.EncodedObject(plumbing.BlobObject, big); err == nil {
				t.Fatal("opened large object for decoding")
			}
			out := &gitTree{files: map[string]object.TreeEntry{}, dirs: map[string][]object.TreeEntry{}}
			budget := 1
			if err := g.addTree(out, tree, "", 0, &budget); err == nil || len(out.files) != 1 {
				t.Fatalf("read past entry budget: err=%v entries=%d", err, len(out.files))
			}
			d := newDaemon(1<<30, 0)
			c := &client{}
			args, _ := json.Marshal(jsonMap{"gitDir": filepath.Join(dir, ".git"), "commit": git("rev-parse", "HEAD"), "checkout": dir})
			view, openErr := d.open(t.Context(), c, args)
			if openErr != nil {
				t.Fatal(openErr)
			}
			id := view.(jsonMap)["viewId"].(string)
			defer d.drop(c, id)
			args, _ = json.Marshal(query{ViewID: id, Path: "small.ts", Config: "tsconfig.json", Position: &point{Character: 19}})
			if _, failure := d.ask(t.Context(), c, "hover", args); failure != notReady {
				t.Fatalf("compiler answered despite an unreadable import: %v", failure)
			}
		})
		if state == "loose" {
			git("gc", "--quiet")
		}
	}
}

func TestIdleClockWaitsForLastClientAndAllowsRestart(t *testing.T) {
	listener := testListener(t)
	addr := listener.Addr().(*net.UnixAddr)
	tick := 5 * time.Millisecond
	idle := 120 * time.Millisecond
	connect := func() *net.UnixConn {
		t.Helper()
		conn, err := net.DialUnix("unix", nil, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		if _, err := io.WriteString(conn, "{\"jsonrpc\":\"2.0\",\"id\":\"1\",\"method\":\"hello\",\"params\":{\"version\":1}}\n"); err != nil {
			t.Fatal(err)
		}
		var reply struct{ Result struct{ Version int } }
		if err := json.NewDecoder(conn).Decode(&reply); err != nil || reply.Result.Version != 1 {
			t.Fatalf("hello: %v %v", reply, err)
		}
		return conn
	}
	done := make(chan error, 1)
	go func() { done <- newDaemon(1<<30, idle).accept(listener, tick) }()
	client := connect()
	select {
	case <-done:
		t.Fatal("idle exit while an authenticated client was connected")
	case <-time.After(2 * idle):
	}
	client.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not exit after its last client disconnected")
	}
	restarted, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.Close() })
	go func() { _ = newDaemon(1<<30, idle).accept(restarted, tick) }()
	connect().Close()
}
