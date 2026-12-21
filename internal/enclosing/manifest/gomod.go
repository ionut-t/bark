package manifest

import (
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/golang"
)

// GoRequire is a module go.mod requires: the path imports name it by, and
// the module and version that run (a replace's, if any).
type GoRequire struct {
	Module, Path, Version string
}

// GoModRequirement returns the module the parsed go.mod m requires
// that holds the package imp: the longest required module path imp is in,
// with the module and version that run, after a replace directive. A
// replace by a local directory, or a module not required, reports false.
func GoModRequirement(m golang.GoMod, imp string) (GoRequire, bool) {
	mod := ""
	for p := range m.Requires {
		if (imp == p || strings.HasPrefix(imp, p+"/")) && len(p) > len(mod) {
			mod = p
		}
	}

	if mod == "" {
		return GoRequire{}, false
	}

	version := m.Requires[mod]
	target, ok := m.Replaces[mod+" "+version]
	if !ok {
		target, ok = m.Replaces[mod]
	}

	if !ok {
		return GoRequire{Module: mod, Path: mod, Version: version}, true
	}

	t := strings.Fields(target)
	if len(t) != 2 || strings.HasPrefix(t[0], ".") || strings.HasPrefix(t[0], "/") {
		return GoRequire{}, false // a local directory: what runs can't be told
	}

	return GoRequire{Module: mod, Path: t[0], Version: t[1]}, true
}
