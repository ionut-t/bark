package manifest

import (
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// CargoManifest holds the subset of Cargo.toml read for dependency
// resolution.
type CargoManifest struct {
	Package           *CargoPackage              `toml:"package"`
	Lib               *CargoLib                  `toml:"lib"`
	Workspace         *CargoWorkspace            `toml:"workspace"`
	Dependencies      map[string]any             `toml:"dependencies"`
	DevDependencies   map[string]any             `toml:"dev-dependencies"`
	BuildDependencies map[string]any             `toml:"build-dependencies"`
	Target            map[string]CargoTargetDeps `toml:"target"`
	Patch             map[string]map[string]any  `toml:"patch"`
	Replace           map[string]any             `toml:"replace"`
	Bin               []CargoTarget              `toml:"bin"`
	Test              []CargoTarget              `toml:"test"`
	Example           []CargoTarget              `toml:"example"`
	Bench             []CargoTarget              `toml:"bench"`
	Invalid           bool                       `toml:"-"`
}

// CargoPackage holds a package's name, edition, build script, optional
// explicit workspace path, and whether Cargo discovers each kind of
// target (nil: the default, true).
type CargoPackage struct {
	Name         string `toml:"name"`
	Edition      any    `toml:"edition"`
	Build        any    `toml:"build"`
	Workspace    string `toml:"workspace"`
	Autolib      *bool  `toml:"autolib"`
	Autobins     *bool  `toml:"autobins"`
	Autotests    *bool  `toml:"autotests"`
	Autoexamples *bool  `toml:"autoexamples"`
	Autobenches  *bool  `toml:"autobenches"`
}

// CargoLib holds a package's custom [lib] name and path, if declared.
type CargoLib struct {
	Name string `toml:"name"`
	Path string `toml:"path"`
}

// CargoTarget is a [[bin]], [[test]], [[example]] or [[bench]] entry.
type CargoTarget struct {
	Name string `toml:"name"`
	Path string `toml:"path"`
}

// CargoWorkspace holds workspace members, excludes, shared package
// fields, and shared dependencies.
type CargoWorkspace struct {
	Members      []string               `toml:"members"`
	Exclude      []string               `toml:"exclude"`
	Package      *CargoWorkspacePackage `toml:"package"`
	Dependencies map[string]any         `toml:"dependencies"`
}

// CargoWorkspacePackage holds the inherited [workspace.package] fields
// Bark reads.
type CargoWorkspacePackage struct {
	Edition string `toml:"edition"`
}

// CargoTargetDeps holds the dependency tables under [target.<cfg>].
type CargoTargetDeps struct {
	Dependencies      map[string]any `toml:"dependencies"`
	DevDependencies   map[string]any `toml:"dev-dependencies"`
	BuildDependencies map[string]any `toml:"build-dependencies"`
}

// CargoDep is a parsed Cargo.toml dependency entry.
type CargoDep struct {
	Pkg         string
	Path        string
	HasVersion  bool
	Workspace   bool
	NonCratesIO bool
	OK          bool
}

// ParseCargoDep parses a single Cargo.toml dependency entry (a version
// string or an inline/standard table).
func ParseCargoDep(raw any) CargoDep {
	switch v := raw.(type) {
	case string:
		return CargoDep{
			HasVersion: strings.TrimSpace(v) != "",
			OK:         true,
		}
	case map[string]any:
		d := CargoDep{OK: true}
		if pkg, exists := v["package"]; exists {
			s, ok := pkg.(string)
			if !ok {
				return CargoDep{}
			}
			d.Pkg = s
		}
		if ver, exists := v["version"]; exists {
			s, ok := ver.(string)
			if !ok {
				return CargoDep{}
			}
			d.HasVersion = strings.TrimSpace(s) != ""
		}
		if ws, exists := v["workspace"]; exists {
			b, ok := ws.(bool)
			if !ok {
				return CargoDep{}
			}
			d.Workspace = b
		}
		if p, exists := v["path"]; exists {
			s, ok := p.(string)
			if !ok {
				return CargoDep{}
			}
			d.Path = s
		}
		for _, k := range []string{"path", "git", "registry", "registry-index"} {
			if _, exists := v[k]; exists {
				d.NonCratesIO = true
				break
			}
		}
		return d
	default:
		return CargoDep{}
	}
}

// CargoLockPkg is one [[package]] entry from Cargo.lock.
type CargoLockPkg struct {
	Name         string   `toml:"name"`
	Version      string   `toml:"version"`
	Source       string   `toml:"source"`
	Checksum     string   `toml:"checksum"`
	Dependencies []string `toml:"dependencies"`
}

// CargoLock holds a parsed Cargo.lock indexed by package name.
type CargoLock struct {
	Packages []CargoLockPkg             `toml:"package"`
	ByName   map[string][]*CargoLockPkg `toml:"-"`
}

// ParseCargoLockDep parses a Cargo.lock dependencies entry:
//   - "name"
//   - "name version"
//   - "name version (source)"
func ParseCargoLockDep(entry string) (name, version, source string) {
	fields := strings.Fields(entry)
	if len(fields) == 0 {
		return "", "", ""
	}
	name = fields[0]
	if len(fields) >= 2 {
		version = fields[1]
	}
	if len(fields) >= 3 && strings.HasPrefix(fields[2], "(") && strings.HasSuffix(fields[2], ")") {
		source = strings.TrimSuffix(strings.TrimPrefix(fields[2], "("), ")")
	}
	return name, version, source
}

// CargoConfigReplacesCratesIO reports whether a Cargo config TOML document is
// malformed or replaces crates-io with another source.
func CargoConfigReplacesCratesIO(src []byte) bool {
	var parsed struct {
		Source map[string]struct {
			ReplaceWith string `toml:"replace-with"`
		} `toml:"source"`
	}
	if toml.Unmarshal(src, &parsed) != nil {
		return true
	}
	rw := strings.TrimSpace(parsed.Source["crates-io"].ReplaceWith)
	return rw != "" && rw != "crates-io"
}
