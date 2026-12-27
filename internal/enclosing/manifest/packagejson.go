package manifest

import "encoding/json"

// PackageJSON is what module resolution reads from a package.json.
type PackageJSON struct {
	Name, Version                string
	Types, Typings, Main, Module string
	Exports                      json.RawMessage
	Workspaces                   json.RawMessage
	Dependencies                 map[string]string
	DevDependencies              map[string]string
	PeerDependencies             map[string]string
	OptionalDependencies         map[string]string
	// ExportsOrdered is Exports decoded with objects in order. The reader
	// of the package.json sets it; Unmarshal leaves it nil.
	ExportsOrdered any `json:"-"`
	// Invalid is set when the file can't be read or parsed.
	Invalid bool `json:"-"`
}

// Dependency returns the version spec pj gives the package name, if it
// declares it. optionalDependencies override dependencies, as in npm.
func (pj *PackageJSON) Dependency(name string) (string, bool) {
	for _, deps := range []map[string]string{pj.OptionalDependencies, pj.Dependencies, pj.DevDependencies, pj.PeerDependencies} {
		if spec, ok := deps[name]; ok {
			return spec, true
		}
	}
	return "", false
}
