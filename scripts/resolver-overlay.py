import json
from pack_guard import prepare as prepare_pack_guard
import sys
from pathlib import Path

upstream = Path(".tooling/upstream/tsc").absolute()
out = Path(sys.argv[1]).resolve()
out.mkdir(parents=True, exist_ok=True)
prepare_pack_guard()
replacements = {}

def replace(file, edits):
    original = upstream / "internal/project" / file
    source = original.read_text()
    for before, after in edits:
        if source.count(before) != 1:
            raise SystemExit(f"Compiler resolver hook anchor changed in {original}: {before!r}")
        source = source.replace(before, after)
    target = out / file
    target.write_text("// Modified by shared-tsserver: add a per-session workspace resolver hook.\n" + source)
    replacements[str(original)] = str(target)
    replacements[str(original.resolve())] = str(target)

replace("session.go", [
    ("type SessionOptions struct {",
     "type SessionOptions struct {\n\tmoduleResolverFactory ModuleResolverFactory"),
    ("func NewSession(init *SessionInit) *Session {", """func NewSession(init *SessionInit) *Session {
	if factory, ok := init.FS.(ModuleResolverFactory); ok {
		options := *init.Options
		options.moduleResolverFactory = factory
		copy := *init
		copy.Options = &options
		init = &copy
	}"""),
])
replace("project.go", [
    ("""		if p.moduleResolverFactory == nil {
			return module.NewResolver(options)
		}
		resolver, cleanup := p.moduleResolverFactory.NewResolver(ctx, options)""",
     """		factory := p.moduleResolverFactory
		if factory == nil {
			factory = p.host.sessionOptions.moduleResolverFactory
		}
		if factory == nil {
			return module.NewResolver(options)
		}
		resolver, cleanup := factory.NewResolver(ctx, options)"""),
])
overlay = out / "overlay.json"
overlay.write_text(json.dumps({"Replace": replacements}))
print(overlay)
