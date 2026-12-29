package main

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/microsoft/TypeScript/tsc/internal/core"
	"github.com/microsoft/TypeScript/tsc/internal/module"
	"github.com/microsoft/TypeScript/tsc/internal/tspath"
	"github.com/microsoft/TypeScript/tsc/internal/vfs"
)

type workspaceFS struct {
	vfs.FS
	view     *viewFS
	once     sync.Once
	packages map[string]string
}

func (w *workspaceFS) NewResolver(_ context.Context, options module.ResolverOptions) (module.Resolver, func()) {
	return &workspaceResolver{Resolver: module.NewResolver(options), workspace: w}, nil
}

type workspaceResolver struct {
	module.Resolver
	workspace *workspaceFS
}

func (r *workspaceResolver) ResolveModuleName(name string, from tspath.RootedFilePath, mode core.ResolutionMode, ref module.ResolvedProjectReference) (*module.ResolvedModule, []module.DiagAndArgs, error) {
	found, diagnostics, err := r.Resolver.ResolveModuleName(name, from, mode, ref)
	if err == nil && !found.IsResolved() {
		if source := r.workspace.resolve(name, path.Dir(from.AsString())); source != nil {
			return source, nil, nil
		}
	}
	return found, diagnostics, err
}

func (w *workspaceFS) resolve(name, fromDir string) *module.ResolvedModule {
	dir, inside := relLogical(fromDir)
	if !inside || packagePath(dir) || !pathOK(name) || strings.HasPrefix(name, "#") {
		return nil
	}
	parts := strings.Split(name, "/")
	count := 1
	if strings.HasPrefix(name, "@") {
		count = 2
		if len(parts) < count {
			return nil
		}
	}
	pkg := strings.Join(parts[:count], "/")
	w.once.Do(w.load)
	for at := workspaceDir(dir); ; at = path.Dir(at) {
		if member := w.packages[path.Join(at, "node_modules", pkg)]; member != "" {
			bases := []string{member + "/src/index", member + "/index", member + "/src/main"}
			if len(parts) > count {
				sub := "/" + strings.Join(parts[count:], "/")
				bases = []string{member + "/src" + sub, member + sub, member + "/src" + sub + "/index", member + sub + "/index"}
			}
			for _, base := range bases {
				for _, ext := range []string{".ts", ".tsx", ".mts", ".js", ".jsx", ".mjs"} {
					candidate := base + ext
					if w.view.trackedRegular(candidate) {
						file := tspath.RootedFilePathFromAbsolute(mount + "/" + candidate)
						return &module.ResolvedModule{ResolvedFileName: file, ResolvedPath: tspath.CaseSensitive.PathKey(file.AsPath()), Extension: ext}
					}
				}
			}
			return nil
		}
		if at == "." {
			return nil
		}
	}
}

func (v *viewFS) trackedRegular(name string) bool {
	if !pathOK(name) || packagePath(name) {
		return false
	}
	mode := v.tree.files[name].Mode
	return mode.IsRegular() || mode == filemode.Executable
}

func workspaceDir(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

var pnpmPackages = regexp.MustCompile("(?m)^packages:[^\\S\\n]*\\n((?:[^\\S\\n]*(?:-.*|#.*)?\\n?)*)")
var pnpmListItem = regexp.MustCompile("(?m)^[ \\t]*-[ \\t]*['\"]?([^'\"#\\n]+)")

func (w *workspaceFS) load() {
	names := map[string]string{}
	patterns := map[string][]string{}
	dirs := []string{}
	for file := range w.view.tree.files {
		if (path.Base(file) != "package.json" && path.Base(file) != "pnpm-workspace.yaml") || !w.view.trackedRegular(file) {
			continue
		}
		text, ok := w.view.readGit(w.view.tree.files[file])
		if !ok {
			continue
		}
		dir := path.Dir(file)
		if path.Base(file) == "pnpm-workspace.yaml" {
			if block := pnpmPackages.FindStringSubmatch(text); block != nil {
				for _, item := range pnpmListItem.FindAllStringSubmatch(block[1], 100) {
					patterns[dir] = append(patterns[dir], strings.TrimSpace(item[1]))
				}
			}
			continue
		}
		var manifest struct {
			Name       string
			Workspaces json.RawMessage
		}
		if json.Unmarshal([]byte(text), &manifest) != nil {
			continue
		}
		if dir != "." && manifest.Name != "" && pathOK(manifest.Name) {
			names[dir] = manifest.Name
			dirs = append(dirs, dir)
		}
		var globs []string
		if json.Unmarshal(manifest.Workspaces, &globs) != nil {
			var object struct{ Packages []string }
			if json.Unmarshal(manifest.Workspaces, &object) == nil {
				globs = object.Packages
			}
		}
		// JSON patterns precede pnpm patterns when both are present.
		patterns[dir] = append(globs, patterns[dir]...)
	}
	sort.Slice(dirs, func(i, j int) bool {
		a, b := dirs[i], dirs[j]
		aDepth, bDepth := strings.Count(a, "/"), strings.Count(b, "/")
		if aDepth != bDepth {
			return aDepth < bDepth
		}
		return a < b
	})
	w.packages = map[string]string{}
	for _, dir := range dirs {
		for root := path.Dir(dir); ; root = path.Dir(root) {
			relative := dir
			if root != "." {
				relative = strings.TrimPrefix(dir, root+"/")
			}
			if workspaceMember(patterns[root], relative) {
				w.packages[path.Join(root, "node_modules", names[dir])] = dir
			}
			if root == "." {
				break
			}
		}
	}
}

func workspaceMember(patterns []string, member string) bool {
	parts := strings.Split(member, "/")
	included := false
	for _, glob := range patterns[:min(100, len(patterns))] {
		glob, exclude := strings.CutPrefix(glob, "!")
		if matchWorkspace(strings.Split(path.Clean(glob), "/"), parts) {
			if exclude {
				return false
			}
			included = true
		}
	}
	return included
}

var workspaceGlobEscape = strings.NewReplacer(`\`, `\\`, "?", `\?`, "[", `\[`, "]", `\]`)

func matchWorkspace(glob, parts []string) bool {
	matches := make([]bool, len(parts)+1)
	matches[0] = true
	for _, segment := range glob {
		if segment == "**" {
			for i := 1; i < len(matches); i++ {
				matches[i] = matches[i] || matches[i-1]
			}
			continue
		}
		pattern := workspaceGlobEscape.Replace(segment)
		for i := len(parts); i > 0; i-- {
			match, _ := path.Match(pattern, parts[i-1])
			matches[i] = matches[i-1] && match
		}
		matches[0] = false
	}
	return matches[len(parts)]
}
