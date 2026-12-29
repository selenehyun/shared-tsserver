package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/microsoft/TypeScript/tsc/internal/core"
	"github.com/microsoft/TypeScript/tsc/internal/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/internal/project"
	"github.com/microsoft/TypeScript/tsc/internal/vfs"
	"github.com/zeebo/xxh3"
)

const protocolVersion = 1

var releaseVersion = "0.1.0-dev"

type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}
type rpcError struct {
	Code    int     `json:"code"`
	Message string  `json:"message"`
	Data    jsonMap `json:"data,omitempty"`
}

func rpc(code int, reason, message string) *rpcError {
	var data jsonMap
	if reason != "" {
		data = jsonMap{"reason": reason}
	}
	return &rpcError{code, message, data}
}

var (
	notReady       = rpc(-32001, "NOT_READY", "view not ready")
	memoryLimit    = rpc(-32002, "MEMORY_LIMIT", "over the memory limit")
	packagesDiffer = rpc(-32003, "PACKAGES_DIFFER", errPackages.Error())
	stopped        = rpc(-32004, "STOPPED", "view or cursor stopped")
	cancelled      = rpc(-32800, "CANCELLED", "request cancelled")
	invalidArgs    = rpc(-32602, "", "invalid parameters")
)

type point struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}
type query struct {
	ViewID             string   `json:"viewId"`
	Path               string   `json:"path"`
	Config             string   `json:"config"`
	Projects           []string `json:"projects"`
	Position           *point   `json:"position"`
	IncludeDeclaration bool     `json:"includeDeclaration"`
	PageSize           int      `json:"pageSize"`
	Limit              int      `json:"limit"`
	Cursor             string   `json:"cursor"`
}
type page struct {
	args      query
	token     string
	items     []lsproto.Location
	truncated bool
	last      time.Time
}

type view struct {
	owner      *client
	id, common string
	fs         *viewFS
	mounted    vfs.FS
	engine     *engine
	available  chan struct{}
	result     *page
	running    int
	last       time.Time
}

type daemon struct {
	reclaim  bool
	closing  bool
	sweep    sync.Mutex
	mu       sync.Mutex
	next     uint64
	views    map[string]*view
	objects  map[string]*gitObjects
	cache    *project.ParseCache
	guard    *contentGuard
	budget   uint64
	idle     time.Duration
	touched  time.Time
	pending  int
	clients  int
	compiles chan struct{}
}

func newDaemon(budget uint64, idle time.Duration) *daemon {
	return &daemon{compiles: make(chan struct{}, 2), budget: budget, idle: idle, touched: time.Now(), views: map[string]*view{}, objects: map[string]*gitObjects{},
		cache: project.NewParseCache(project.RefCountCacheOptions{}), guard: &contentGuard{entries: map[xxh3.Uint128]contentEntry{}}}
}
func memory() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.Sys - m.HeapReleased
}
func (d *daemon) nextID() string {
	d.next++
	return strconv.FormatUint(d.next, 36)
}
func (d *daemon) takeStore(common, alternate string) (*gitObjects, string, error) {
	key, err := packGeneration(common, alternate)
	if err != nil {
		return nil, "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.objects[key]
	if g == nil {
		var err error
		g, err = newGitObjects(common, alternate)
		if err != nil {
			return nil, "", err
		}
		g.refresh = func() (*gitObjects, func()) {
			current, currentKey, err := d.takeStore(common, alternate)
			if err != nil {
				return nil, nil
			}
			if currentKey == key {
				d.releaseStore(currentKey)
				return nil, nil
			}
			return current, func() { d.releaseStore(currentKey) }
		}
		d.objects[key] = g
	}
	g.refs++
	return g, key, nil
}
func (d *daemon) releaseStore(common string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.objects[common]
	g.refs--
	if g.refs == 0 {
		delete(d.objects, common)
		g.close()
	}
}
func (d *daemon) dispose(v *view) {
	v.engine.close()
	v.fs.close()
	d.releaseStore(v.common)
	d.mu.Lock()
	d.reclaim = true
	d.mu.Unlock()
}
func (d *daemon) room() bool {
	if memory() <= d.budget {
		return true
	}
	d.sweep.Lock()
	defer d.sweep.Unlock()
	debug.FreeOSMemory()
	for memory() > d.budget {
		d.mu.Lock()
		var oldest *view
		for _, v := range d.views {
			if v.running == 0 && (oldest == nil || v.last.Before(oldest.last)) {
				oldest = v
			}
		}
		if oldest != nil {
			delete(d.views, oldest.id)
		}
		d.mu.Unlock()
		if oldest == nil {
			return false
		}
		d.dispose(oldest)
		debug.FreeOSMemory()
	}
	return true
}
func (d *daemon) open(ctx context.Context, c *client, params json.RawMessage) (any, *rpcError) {
	var a struct {
		GitDir, Commit, Checkout, Alternate string
		AllowPackagesDiffer                 bool
	}
	if json.Unmarshal(params, &a) != nil || !commitID.MatchString(a.Commit) || !filepath.IsAbs(a.GitDir) || !filepath.IsAbs(a.Checkout) {
		return nil, invalidArgs
	}
	common, err := commonGitDir(a.GitDir)
	if err != nil {
		return nil, notReady
	}
	var alternate string
	if a.Alternate != "" {
		if !filepath.IsAbs(a.Alternate) || filepath.Base(filepath.Clean(a.Alternate)) != "objects" {
			return nil, invalidArgs
		}
		alternate, err = commonGitDir(filepath.Dir(a.Alternate))
		if err != nil {
			return nil, notReady
		}
	}
	git, common, err := d.takeStore(common, alternate)
	if err != nil {
		return nil, notReady
	}
	keep := false
	defer func() {
		if !keep {
			d.releaseStore(common)
		}
	}()
	donor, names, err := openDonor(a.Checkout)
	if err != nil {
		return nil, notReady
	}
	tree, err := git.tree(a.Commit)
	if err != nil {
		donor.Close()
		return nil, notReady
	}
	vf := &viewFS{git: git, tree: tree, donor: donor, donorNames: names, guard: d.guard, seen: map[xxh3.Uint128]struct{}{}}
	defer func() {
		if !keep {
			vf.close()
		}
	}()
	packageErr := vf.checkPackages()
	differ := errors.Is(packageErr, errPackages)
	if differ && !a.AllowPackagesDiffer {
		return nil, packagesDiffer
	}
	if packageErr != nil && !differ {
		return nil, notReady
	}
	mounted := vf.mounted()
	engine, err := startEngine(ctx, mounted, d.cache)
	if err != nil {
		return nil, notReady
	}
	if ctx.Err() != nil || !d.room() {
		engine.close()
		if ctx.Err() != nil {
			return nil, cancelled
		}
		return nil, memoryLimit
	}

	d.mu.Lock()
	id := d.nextID()
	d.views[id] = &view{id: id, common: common, owner: c, fs: vf, mounted: mounted, engine: engine, last: time.Now(), available: make(chan struct{}, 1)}
	d.mu.Unlock()
	keep = true
	return jsonMap{"viewId": id, "packagesDiffer": differ}, nil
}

func (d *daemon) drop(c *client, id string) bool {
	d.mu.Lock()
	v := d.views[id]
	if v == nil || v.owner != c {
		d.mu.Unlock()
		return false
	}
	delete(d.views, id)
	if v.running != 0 {
		// The last request releases resources after it has stopped using them.
		d.mu.Unlock()
		return true
	}
	d.mu.Unlock()
	d.dispose(v)
	return true
}

func (d *daemon) dropClient(c *client) {
	d.mu.Lock()
	ids := []string{}
	for id, v := range d.views {
		if v.owner == c {
			ids = append(ids, id)
		}
	}
	d.mu.Unlock()
	for _, id := range ids {
		d.drop(c, id)
	}
}

func (d *daemon) ask(ctx context.Context, c *client, method string, params json.RawMessage) (any, *rpcError) {
	var q query
	if json.Unmarshal(params, &q) != nil || q.ViewID == "" || !pathOK(q.Path) || q.Position == nil ||
		q.Position.Line < 0 || q.Position.Line > 1<<32-1 || q.Position.Character < 0 || q.Position.Character > 1<<32-1 || q.PageSize < 0 || q.PageSize > 200 || q.Limit < 0 || q.Limit > 25000 {
		return nil, invalidArgs
	}
	if q.Config != "" && (!pathOK(q.Config) || packagePath(q.Config) || !strings.HasSuffix(q.Config, ".json")) {
		return nil, invalidArgs
	}
	if len(q.Projects) > 15 || len(q.Projects) > 0 && (method != "references" || q.Config == "") {
		return nil, invalidArgs
	}
	seen := map[string]bool{q.Config: true}
	for _, config := range q.Projects {
		if seen[config] || !pathOK(config) || packagePath(config) || !strings.HasSuffix(config, ".json") {
			return nil, invalidArgs
		}
		seen[config] = true
	}
	d.mu.Lock()
	v := d.views[q.ViewID]
	if v == nil || v.owner != c {
		d.mu.Unlock()
		return nil, stopped
	}
	v.running++
	v.last = time.Now()
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		v.running--
		v.last = time.Now()
		dispose := v.running == 0 && d.views[v.id] == nil
		d.mu.Unlock()
		if dispose {
			d.dispose(v)
		}
	}()
	select {
	case <-ctx.Done():
		return nil, cancelled
	case v.available <- struct{}{}:
	}
	defer func() { <-v.available }()
	if v.fs.invalid() {
		return nil, notReady
	}
	if method == "packageVersion" {
		if !packagePath(q.Path) || !strings.HasSuffix(q.Path, "/package.json") {
			return nil, invalidArgs
		}
		_, file, ok := v.fs.resolve(q.Path)
		if !ok || file == nil {
			return nil, notReady
		}
		defer file.Close()
		text, ok := readRegular(file)
		var manifest struct{ Name, Version string }
		if !ok || json.Unmarshal([]byte(text), &manifest) != nil {
			return nil, notReady
		}
		return jsonMap{"name": manifest.Name, "version": manifest.Version}, nil
	}
	if q.Cursor != "" {
		if method != "references" {
			return nil, invalidArgs
		}
		return v.nextPage(q)
	}

	var result json.RawMessage
	var err error
	if q.Config != "" {
		for config := range seen {
			mode := v.fs.tree.files[config].Mode
			if mode != filemode.Regular && mode != filemode.Executable {
				return nil, invalidArgs
			}
		}
		result, err = v.engine.named(ctx, method, q)
	} else {
		if err := v.engine.open(v.mounted, q.Path); err != nil {
			return nil, notReady
		}
		params := jsonMap{"textDocument": jsonMap{"uri": viewURI(q.Path)}, "position": q.Position}
		if method == "references" {
			params["context"] = jsonMap{"includeDeclaration": q.IncludeDeclaration}
		}
		result, err = v.engine.call(ctx, "textDocument/"+method, params)
	}
	if ctx.Err() != nil {
		return nil, cancelled
	}
	if v.fs.invalid() {
		return nil, notReady
	}
	if method == "references" {
		var scope *incompleteReferenceScope
		if errors.As(err, &scope) {
			return jsonMap{"items": []lsproto.Location{}, "nextCursor": nil, "incomplete": true, "projects": scope.projects}, nil
		}
		if errors.Is(err, errReferenceScope) {
			return jsonMap{"items": []lsproto.Location{}, "nextCursor": nil, "incomplete": true, "projects": []string{}}, nil
		}
	}
	if err != nil {
		return nil, notReady
	}
	if memory() > d.budget && !d.room() {
		d.drop(c, v.id)
		return nil, memoryLimit
	}
	if method != "references" {
		return result, nil
	}
	var locations []lsproto.Location
	if json.Unmarshal(result, &locations) != nil {
		return nil, notReady
	}
	order := func(a, b lsproto.Location) int {
		return cmp.Or(cmp.Compare(a.Uri.FileName().AsString(), b.Uri.FileName().AsString()),
			lsproto.ComparePositions(a.Range.Start, b.Range.Start),
			lsproto.ComparePositions(a.Range.End, b.Range.End))
	}
	slices.SortStableFunc(locations, order)
	locations = slices.CompactFunc(locations, func(a, b lsproto.Location) bool { return order(a, b) == 0 })
	max := q.Limit
	if max == 0 {
		max = 2000
	}
	truncated := len(locations) > max
	if truncated {
		locations = locations[:max:max]
	}
	// Copy the slice so its backing
	// array does not retain unreturned elements after applying the total limit.
	retained := append([]lsproto.Location{}, locations...)
	d.mu.Lock()
	token := d.nextID()
	d.mu.Unlock()
	v.result = &page{args: q, token: token, items: retained, truncated: truncated, last: time.Now()}
	q.Cursor = token
	return v.nextPage(q)
}

func (v *view) nextPage(q query) (any, *rpcError) {
	p := v.result
	if p == nil || p.token != q.Cursor || time.Since(p.last) > time.Minute {
		return nil, stopped
	}
	if p.args.Path != q.Path || *p.args.Position != *q.Position || p.args.PageSize != q.PageSize ||
		p.args.Config != q.Config || !slices.Equal(p.args.Projects, q.Projects) || p.args.Limit != q.Limit || p.args.IncludeDeclaration != q.IncludeDeclaration {
		return nil, invalidArgs
	}
	size := q.PageSize
	if size == 0 {
		size = 100
	}
	size = min(size, len(p.items))
	items := append([]lsproto.Location{}, p.items[:size]...)
	clear(p.items[:size])
	p.items = p.items[size:]
	p.last = time.Now()
	var next any
	if len(p.items) > 0 {
		next = p.token
	} else {
		v.result = nil
	}
	projects := []string{}
	if p.args.Config != "" {
		projects = append(projects, p.args.Config)
		projects = append(projects, p.args.Projects...)
	}
	return jsonMap{"items": items, "nextCursor": next, "truncated": p.truncated, "incomplete": p.truncated, "projects": projects}, nil
}

func (d *daemon) handle(ctx context.Context, c *client, m request) (any, *rpcError) {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return nil, stopped
	}
	d.pending++
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.pending--; d.mu.Unlock() }()
	if m.Method == "closeView" {
		var p struct{ ViewID string }
		if json.Unmarshal(m.Params, &p) != nil || p.ViewID == "" {
			return nil, invalidArgs
		}
		if !d.drop(c, p.ViewID) {
			return nil, stopped
		}
		return nil, nil
	}
	switch m.Method {
	case "openView", "hover", "definition", "references", "packageVersion":
		select {
		case d.compiles <- struct{}{}:
			defer func() { <-d.compiles }()
		default:
			return nil, memoryLimit
		}
		if !d.room() {
			return nil, memoryLimit
		}
	default:
		return nil, rpc(-32601, "", "method not found")
	}
	if m.Method == "openView" {
		return d.open(ctx, c, m.Params)
	}
	return d.ask(ctx, c, m.Method, m.Params)
}

type client struct {
	conn    *net.UnixConn
	write   sync.Mutex
	mu      sync.Mutex
	pending map[string]context.CancelFunc
}

func (c *client) reply(id json.RawMessage, result any, err *rpcError) {
	r := jsonMap{"jsonrpc": "2.0", "id": id}
	if err == nil {
		r["result"] = result
	} else {
		r["error"] = err
	}
	c.write.Lock()
	defer c.write.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if json.NewEncoder(c.conn).Encode(r) != nil {
		_ = c.conn.Close()
	}
}

const helloTimeout = 5 * time.Second
const idleTimeout = 10 * time.Minute

func (d *daemon) client(conn *net.UnixConn) {
	defer conn.Close()
	if !sameUser(conn) {
		return
	}
	c := &client{conn: conn, pending: map[string]context.CancelFunc{}}
	ctx, cancel := context.WithCancel(context.Background())
	var requests sync.WaitGroup
	hello := false
	defer func() {
		if hello {
			d.mu.Lock()
			d.clients--
			d.pending++ // Keep the daemon alive until disconnect cleanup finishes.
			d.touched = time.Now()
			d.mu.Unlock()
		}
		cancel()
		requests.Wait()
		d.dropClient(c)
		if hello {
			d.mu.Lock()
			d.pending--
			d.mu.Unlock()
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
	scan := bufio.NewScanner(conn)
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		var m request
		if json.Unmarshal(scan.Bytes(), &m) != nil || m.Version != "2.0" || m.Method == "" {
			c.reply(nil, nil, rpc(-32600, "", "invalid request"))
			continue
		}
		if m.Method == "$/cancelRequest" && len(m.ID) == 0 {
			var p struct{ ID string }
			if json.Unmarshal(m.Params, &p) == nil {
				c.mu.Lock()
				if cancel := c.pending[p.ID]; cancel != nil {
					cancel()
				}
				c.mu.Unlock()
			}
			continue
		}
		if len(m.ID) == 0 {
			continue
		}
		var id string
		if json.Unmarshal(m.ID, &id) != nil || id == "" || len(id) > 128 {
			c.reply(m.ID, nil, rpc(-32600, "", "invalid request ID"))
			continue
		}
		if !hello {
			var p struct{ Version int }
			if m.Method != "hello" || json.Unmarshal(m.Params, &p) != nil || p.Version != protocolVersion {
				c.reply(m.ID, nil, invalidArgs)
				continue
			}
			d.mu.Lock()
			if d.closing {
				d.mu.Unlock()
				return
			}
			d.clients++
			d.mu.Unlock()
			hello = true
			_ = conn.SetReadDeadline(time.Time{})
			c.reply(m.ID, jsonMap{"version": protocolVersion}, nil)
			continue
		}
		requestCtx, done := context.WithCancel(ctx)
		c.mu.Lock()
		_, duplicate := c.pending[id]
		full := len(c.pending) >= 24
		if !duplicate && !full {
			c.pending[id] = done
		}
		c.mu.Unlock()
		if duplicate || full {
			done()
			c.reply(m.ID, nil, invalidArgs)
			continue
		}
		requests.Add(1)
		go func() {
			defer requests.Done()
			defer done()
			result, err := d.handle(requestCtx, c, m)
			if requestCtx.Err() != nil {
				if m.Method == "openView" && err == nil {
					d.drop(c, result.(jsonMap)["viewId"].(string))
				}
				result, err = nil, cancelled
			}
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
			c.reply(m.ID, result, err)
		}()
	}
}

func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 || !owns(st) {
		return fs.ErrPermission
	}
	return nil
}

func serve() error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return errors.New("local transport unavailable on this platform")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	base, dir := filepath.Join(home, ".shared-tsserver"), filepath.Join(home, ".shared-tsserver", "run")
	if err := privateDir(base); err != nil {
		return err
	}
	if err := privateDir(dir); err != nil {
		return err
	}
	lock, err := lockFile(dir)
	if err != nil {
		return fmt.Errorf("server already running or socket directory unavailable: %w", err)
	}
	defer lock.Close()
	socket := filepath.Join(dir, "server.sock")
	if st, err := os.Lstat(socket); err == nil {
		if st.Mode()&os.ModeSocket == 0 || !owns(st) {
			return fs.ErrPermission
		}
		if err := os.Remove(socket); err != nil {
			return err
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		return err
	}
	budget := uint64(2048)
	if raw := os.Getenv("SHARED_TSSERVER_MEMORY_MIB"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || n < 128 {
			return errors.New("invalid SHARED_TSSERVER_MEMORY_MIB")
		}
		budget = n
	}
	debug.SetMemoryLimit(min(debug.SetMemoryLimit(-1), int64(budget<<20)))
	if _, configured := os.LookupEnv("GOGC"); !configured {
		// Avoid extra collections while the compiler builds a project under the memory limit.
		debug.SetGCPercent(200)
	}
	d := newDaemon(budget<<20, idleTimeout)
	return d.accept(listener, time.Second)
}

func (d *daemon) accept(listener *net.UnixListener, interval time.Duration) error {
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				d.mu.Lock()
				idle := d.clients == 0 && d.pending == 0 && time.Since(d.touched) >= d.idle
				if idle {
					d.closing = true
				}
				reclaim := d.pending == 0 && d.reclaim
				if reclaim {
					d.reclaim = false
				}
				d.mu.Unlock()
				if idle {
					_ = listener.Close()
					return
				}
				if reclaim {
					debug.FreeOSMemory()
				}
				if memory() > d.budget {
					_ = d.room()
				}
			}
		}
	}()
	slots := make(chan struct{}, 32)
	for {
		conn, err := listener.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
			go func() { defer func() { <-slots }(); d.client(conn) }()
		default:
			conn.Close()
		}
	}
}

func main() {
	if slices.Equal(os.Args[1:], []string{"licenses"}) {
		if _, err := fmt.Print(thirdPartyNotices); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if slices.Equal(os.Args[1:], []string{"version", "--json"}) {
		if err := json.NewEncoder(os.Stdout).Encode(jsonMap{
			"name": "shared-tsserver", "version": releaseVersion, "protocol": protocolVersion, "typescript": core.Version(),
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: shared-tsserver serve | version --json | licenses")
		os.Exit(2)
	}
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
