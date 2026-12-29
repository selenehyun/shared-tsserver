package main

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microsoft/TypeScript/tsc/internal/ast"
	"github.com/microsoft/TypeScript/tsc/internal/astnav"
	"github.com/microsoft/TypeScript/tsc/internal/bundled"
	"github.com/microsoft/TypeScript/tsc/internal/checker"
	"github.com/microsoft/TypeScript/tsc/internal/collections"
	"github.com/microsoft/TypeScript/tsc/internal/compiler"
	"github.com/microsoft/TypeScript/tsc/internal/ls"
	"github.com/microsoft/TypeScript/tsc/internal/ls/lsconv"
	"github.com/microsoft/TypeScript/tsc/internal/lsp"
	"github.com/microsoft/TypeScript/tsc/internal/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/internal/project"
	"github.com/microsoft/TypeScript/tsc/internal/spanmap"
	"github.com/microsoft/TypeScript/tsc/internal/tspath"
	"github.com/microsoft/TypeScript/tsc/internal/vfs"
)

type jsonMap = map[string]any

type lspMessage struct {
	ID     json.RawMessage
	Method string
	Result json.RawMessage
	Error  *struct {
		Code    int
		Message string
	}
}

type engine struct {
	initialized   bool
	conn          net.Conn
	outgoing      sync.Mutex
	incoming      chan lspMessage
	done          chan struct{}
	serverDone    chan struct{}
	seq           int
	cancel        context.CancelFunc
	opened        map[string]bool
	session       *project.Session
	namedSnapshot *project.Snapshot
	configs       map[string]bool
}

func startEngine(ctx context.Context, fs vfs.FS, cache *project.ParseCache) (*engine, error) {
	client, service := net.Pipe()
	runCtx, cancel := context.WithCancel(context.Background())
	e := &engine{conn: client, incoming: make(chan lspMessage, 1), done: make(chan struct{}), serverDone: make(chan struct{}), cancel: cancel, opened: map[string]bool{}, configs: map[string]bool{}}
	upstream := lsp.NewServer(&lsp.ServerOptions{
		In: lsp.ToReader(service), Out: lsp.ToWriter(service), Err: io.Discard,
		FS: fs, Cwd: tspath.RootedDirectoryPathFromAbsolute(mount), DefaultLibraryPath: bundled.LibPath(), ParseCache: cache,
	})
	go func() {
		defer close(e.serverDone)
		_ = upstream.Run(runCtx)
		service.Close()
		if s := upstream.Session(); s != nil && s.Snapshot() != nil {
			s.Close()
		}
	}()
	go e.readLoop(runCtx)
	_, err := e.call(ctx, "initialize", jsonMap{
		"rootUri": "file://" + mount, "processId": nil,
		"capabilities": jsonMap{
			"general":      jsonMap{"positionEncodings": []string{"utf-16"}},
			"textDocument": jsonMap{"hover": jsonMap{"contentFormat": []string{"markdown"}}},
			"workspace":    jsonMap{"didChangeWatchedFiles": jsonMap{"dynamicRegistration": true}},
		},
		"initializationOptions": jsonMap{"disablePushDiagnostics": true, "runExternalCode": false},
	})
	if err == nil {
		err = e.notify("initialized", jsonMap{})
	}
	if err == nil {
		// The notification handler publishes the session after the transport write.
		select {
		case <-upstream.InitComplete():
			e.session = upstream.Session()
			if e.session == nil {
				err = errors.New("language service session unavailable")
			}
		case <-ctx.Done():
			err = ctx.Err()
		case <-e.done:
			err = io.EOF
		}
	}
	if err != nil {
		e.close()
		return nil, err
	}
	e.initialized = true
	return e, nil
}

func (e *engine) close() {
	if e.namedSnapshot != nil {
		e.namedSnapshot.Deref()
	}
	if e.initialized {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if _, err := e.call(ctx, "shutdown", nil); err == nil {
			_ = e.write(jsonMap{"method": "exit"})
		}
		cancel()
	}
	e.cancel()
	e.conn.Close()
	<-e.serverDone
	<-e.done
}
func (e *engine) write(m jsonMap) error {
	m["jsonrpc"] = "2.0"
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	e.outgoing.Lock()
	defer e.outgoing.Unlock()
	_ = e.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := fmt.Fprintf(e.conn, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return err
	}
	_, err = e.conn.Write(data)
	return err
}

func (e *engine) readLoop(ctx context.Context) {
	defer close(e.done)
	defer e.conn.Close()
	r := bufio.NewReader(e.conn)
	for {
		size := 0
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
				size, err = strconv.Atoi(strings.TrimSpace(value))
				if err != nil || size < 1 || size > 48<<20 {
					return
				}
			}
		}
		if size == 0 {
			return
		}
		buf := make([]byte, size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		var msg lspMessage
		if err := json.Unmarshal(buf, &msg); err != nil {
			return
		}
		if len(msg.ID) == 0 {
			continue
		}
		if msg.Method != "" {
			if err := e.write(jsonMap{"id": msg.ID, "result": nil}); err != nil {
				return
			}
			continue
		}
		select {
		case e.incoming <- msg:
		case <-ctx.Done():
			return
		}
	}
}

func (e *engine) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.seq++
	id := e.seq
	msg := jsonMap{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if err := e.write(msg); err != nil {
		return nil, err
	}
	want := strconv.Itoa(id)
	for {
		select {
		case <-ctx.Done():
			_ = e.notify("$/cancelRequest", jsonMap{"id": id})
			return nil, ctx.Err()
		case <-e.done:
			return nil, io.EOF
		case reply := <-e.incoming:
			if string(reply.ID) != want {
				continue
			}
			if reply.Error != nil {
				return nil, errors.New(reply.Error.Message)
			}
			return reply.Result, nil
		}
	}
}
func (e *engine) notify(method string, params any) error {
	return e.write(jsonMap{"method": method, "params": params})
}
func (e *engine) open(fs vfs.FS, name string) error {
	if e.opened[name] {
		return nil
	}
	data, ok := fs.ReadFile(tspath.RootedFilePathFromAbsolute(mount + "/" + name))
	if !ok {
		return errors.New("file unavailable in view")
	}
	ext := path.Ext(name)
	kind := "typescript"
	switch ext {
	case ".tsx":
		kind = "typescriptreact"
	case ".js", ".cjs", ".mjs":
		kind = "javascript"
	case ".jsx":
		kind = "javascriptreact"
	case ".json":
		kind = "json"
	}
	err := e.notify("textDocument/didOpen", jsonMap{"textDocument": jsonMap{
		"uri": viewURI(name), "languageId": kind, "version": 1, "text": data,
	}})
	if err == nil {
		e.opened[name] = true
	}
	return err
}

// Explicit projects use the same language service as LSP, with a program selected by config instead of the document default.
func (e *engine) named(ctx context.Context, method string, q query) (json.RawMessage, error) {
	configKey := namedConfigKey(q.Config)
	options := append([]string{q.Config}, q.Projects...)
	if err := e.ensureProjects(ctx, options); err != nil {
		return nil, err
	}
	snap := e.namedSnapshot
	p := snap.ProjectCollection.ConfiguredProject(configKey)
	uri := lsproto.DocumentUri(viewURI(q.Path))
	if p == nil || p.GetProgram() == nil || !p.HasFile(uri.FileName()) {
		return nil, errors.New("file is not in the named project")
	}
	service := ls.NewLanguageService(p.ID(), p.GetProgram(), snap, uri.FileName().AsString())
	ctx = e.session.WithCurrentLocale(ctx)
	caps := &lsproto.ResolvedClientCapabilities{}
	caps.TextDocument.Hover.ContentFormat = []lsproto.MarkupKind{lsproto.MarkupKindMarkdown}
	ctx = lsproto.WithClientCapabilities(ctx, caps)
	position := lsproto.Position{Line: uint32(q.Position.Line), Character: uint32(q.Position.Character)}
	var response any
	var err error
	if method == "hover" {
		hover, hoverErr := service.ProvideHover(ctx, &lsproto.HoverParams{TextDocument: lsproto.TextDocumentIdentifier{Uri: uri}, Position: position})
		if hoverErr == nil && hover.Hover != nil {
			noteOverloads(ctx, p.GetProgram(), snap.Converters(), uri, position, hover.Hover)
		}
		response, err = hover, hoverErr
	} else if method == "references" {
		var scope ls.CrossProjectOrchestrator
		if len(q.Projects) > 0 {
			fixed := &fixedReferenceProjects{snapshot: snap, primary: p, origin: uri}
			for _, name := range options {
				member := snap.ProjectCollection.ConfiguredProject(namedConfigKey(name))
				if member == nil || member.GetProgram() == nil {
					return nil, errors.New("reference project unavailable")
				}
				fixed.projects = append(fixed.projects, member)
			}
			scope = fixed
		}
		refs, refsErr := service.ProvideReferences(ctx, &lsproto.ReferenceParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: uri}, Position: position,
			Context: &lsproto.ReferenceContext{IncludeDeclaration: q.IncludeDeclaration},
		}, scope)
		response, err = refs, refsErr
		if fixed, ok := scope.(*fixedReferenceProjects); ok && err == nil {
			searched := []string{q.Config}
			for i, member := range fixed.projects[1:] {
				if _, used := fixed.searched.Load(member.Id()); used {
					searched = append(searched, q.Projects[i])
				}
			}
			if len(searched) != len(options) {
				return nil, &incompleteReferenceScope{projects: searched}
			}
		}
	} else {
		response, err = service.ProvideDefinition(ctx, uri, position)
	}
	if err != nil {
		return nil, err
	}
	return jsonv2.Marshal(response)
}

type incompleteReferenceScope struct{ projects []string }

func (e *incompleteReferenceScope) Error() string { return "reference scope incomplete" }

var errReferenceScope = errors.New("reference scope incomplete")

func namedConfigKey(name string) tspath.PathKey {
	return tspath.CaseSensitive.PathKey(tspath.RootedPathFromAbsolute(mount + "/" + name))
}

func (e *engine) ensureProjects(ctx context.Context, names []string) error {
	request := &project.APISnapshotRequest{
		OpenProjects:   collections.NewSetFromItems[tspath.RootedFilePath](),
		EnsurePrograms: collections.NewSetFromItems[project.ID](),
	}
	var loading []string
	for _, name := range names {
		if e.configs[name] {
			continue
		}
		loading = append(loading, name)
		request.OpenProjects.Add(tspath.RootedFilePathFromAbsolute(mount + "/" + name))
		request.EnsurePrograms.Add(project.ConfiguredProjectIDFromPathKey(namedConfigKey(name)).AsID())
	}
	if len(loading) == 0 {
		return nil
	}
	if len(e.configs)+len(loading) > 16 {
		return errReferenceScope
	}
	snap, err := e.session.APIUpdate(ctx, project.FileChangeSummary{}, request)
	if err != nil {
		return err
	}
	if e.namedSnapshot != nil {
		e.namedSnapshot.Deref()
	}
	e.namedSnapshot = snap
	for _, name := range loading {
		e.configs[name] = true
	}
	return nil
}

type fixedReferenceProjects struct {
	snapshot *project.Snapshot
	primary  *project.Project
	origin   lsproto.DocumentUri
	projects []ls.Project
	searched sync.Map
}

func (f *fixedReferenceProjects) GetDefaultProject() ls.Project { return f.primary }

func (f *fixedReferenceProjects) GetAllProjectsForInitialRequest() []ls.Project {
	projects, _ := f.GetProjectsForFile(context.Background(), f.origin)
	return projects
}

func (f *fixedReferenceProjects) GetProjectsForFile(_ context.Context, uri lsproto.DocumentUri) ([]ls.Project, error) {
	var found []ls.Project
	for _, p := range f.projects {
		if p.HasFile(uri.FileName()) {
			found = append(found, p)
		}
	}
	return found, nil
}

func (f *fixedReferenceProjects) GetLanguageServiceForProjectWithFile(_ context.Context, p ls.Project, uri lsproto.DocumentUri) *ls.LanguageService {
	if !p.HasFile(uri.FileName()) {
		return nil
	}
	f.searched.Store(p.Id(), true)
	return ls.NewLanguageService(p.(*project.Project).ID(), p.GetProgram(), f.snapshot, uri.FileName().AsString())
}

func (f *fixedReferenceProjects) GetProjectsLoadingProjectTree(context.Context, *collections.Set[tspath.PathKey]) iter.Seq[ls.Project] {
	return func(func(ls.Project) bool) {}
}

// Native hover displays only the selected signature at a call site.
func noteOverloads(ctx context.Context, program *compiler.Program, converters *lsconv.Converters, uri lsproto.DocumentUri, position lsproto.Position, hover *lsproto.Hover) {
	content := hover.Contents.MarkupContent
	if content == nil {
		return
	}
	info, rest, ok := strings.Cut(content.Value, "\n```")
	if !ok || strings.Count(info, "\n") != 1 {
		return
	}
	file := program.GetSourceFile(uri.FileName())
	for _, at := range converters.FromLSPPositionForSourceFile(file, position, spanmap.FeatureHover) {
		if !at.Fidelity.IsSingleSegment() {
			continue
		}
		callee := astnav.GetTouchingPropertyName(at.Script, int(at.Position))
		if !ast.IsIdentifier(callee) || callee.Parent == nil {
			continue
		}
		if ast.IsPropertyAccessExpression(callee.Parent) && callee.Parent.Name() == callee {
			callee = callee.Parent
		}
		if callee.Parent == nil || !ast.IsCallExpression(callee.Parent) || callee.Parent.Expression() != callee {
			continue
		}
		c, done := program.GetTypeCheckerForFile(ctx, at.Script)
		t := c.RemoveMissingOrUndefinedType(c.GetTypeAtLocation(callee))
		extra := len(c.GetSignaturesOfType(t, checker.SignatureKindCall)) - 1
		done()
		if extra > 0 {
			label := "overload"
			if extra > 1 {
				label += "s"
			}
			content.Value = fmt.Sprintf("%s (+%d %s)\n```%s", info, extra, label, rest)
		}
		return
	}
}
