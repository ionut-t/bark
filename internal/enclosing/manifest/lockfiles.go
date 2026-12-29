package manifest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
)

var (
	// PyHash is a Python distribution file's hash as a lockfile records it:
	// sha256:….
	PyHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

	// pySeparators is a run of the separators PEP 503 treats as one when it
	// normalizes a distribution's name.
	pySeparators = regexp.MustCompile(`[-_.]+`)

	// requirement is a requirements line pinned with == or ===: name, any
	// extras, the version (PEP 508 allows parentheses around it and its
	// operator), and an optional environment marker. It doesn't cover
	// several specifiers (==1.0,!=1.1), a wildcard (==1.*) or a URL.
	requirement = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*(?:===?\s*([A-Za-z0-9.+!_-]+)|\(\s*===?\s*([A-Za-z0-9.+!_-]+)\s*\))\s*(;.*)?$`)

	// requirementComment is a requirements line's trailing # comment.
	requirementComment = regexp.MustCompile(`(?:^|\s+)#.*$`)

	// requirementOption is where a requirements line's pip options begin:
	// --hash and the other -- options, or -C.
	requirementOption = regexp.MustCompile(`\s+(?:--|-C(?:\s|=|$))`)
)

// Pins maps a package name, as normalized for its ecosystem (see
// PinName), to the versions a lockfile pins for it. "" is a version that
// can't be told (see RequirementsPins).
type Pins map[string][]string

// Hashes maps a package at a version, "name@version" for npm and
// "name==version" for Python (name normalized, see PinName), to the
// integrity hashes a lockfile records for it: npm's tarball integrity
// (sha512-…), a Python distribution's files' sha256:….
type Hashes map[string][]string

// LockPathPins holds the install-path and dependency-graph pins an npm
// lockfile records:
//   - Paths maps a node_modules install path relative to the lockfile's
//     directory ("node_modules/zod", "node_modules/a/node_modules/zod",
//     "apps/web/node_modules/zod") to its pinned version ("" when the
//     entry is an alias, link, or conflicting).
//   - Exact is true when Paths lists every installed node_modules path
//     (package-lock.json, npm-shrinkwrap.json, bun.lock).
//   - HasImporters is true for pnpm-lock.yaml files that declare
//     importers or root dependency groups: an importer path absent from
//     Paths is rejected rather than falling back to another importer.
//   - PathHashes maps an install path to the integrity hashes recorded
//     for that entry (package-lock.json, npm-shrinkwrap.json, bun.lock):
//     the same version can come from another registry with another
//     artifact, so a path's hashes, not its version's, say what to fetch.
//   - PkgDeps maps "parent@version" to each direct dependency's pinned
//     version ("" when snapshots disagree or it is an alias/link), for
//     pnpm dependency-to-dependency lookups.
type LockPathPins struct {
	Paths        map[string]string
	PathHashes   Hashes
	PkgDeps      map[string]map[string]string
	Exact        bool
	HasImporters bool
}

// Set records version as the pin of installPath. An install path recorded
// again with another version is recorded as "": conflicting.
func (lp *LockPathPins) Set(installPath, version string) {
	if lp.Paths == nil {
		lp.Paths = map[string]string{}
	}
	version = strings.Trim(strings.TrimSpace(version), "\"'")
	if prev, seen := lp.Paths[installPath]; seen && prev != version {
		lp.Paths[installPath] = ""
		return
	}
	lp.Paths[installPath] = version
}

// SetHash records integrity hashes for the entry at installPath.
func (lp *LockPathPins) SetHash(installPath, integrity string) {
	if lp.PathHashes == nil {
		lp.PathHashes = Hashes{}
	}
	lp.PathHashes.Add(installPath, integrity)
}

// Add records each hash in hash, a whitespace-separated list that may be
// quoted, for key, skipping the ones already recorded.
func (h Hashes) Add(key, hash string) {
	for f := range strings.FieldsSeq(strings.Trim(strings.TrimSpace(hash), "\"'")) {
		if !slices.Contains(h[key], f) {
			h[key] = append(h[key], f)
		}
	}
}

// Add records version, unquoted, as a pin of name, unless either is empty or
// the version is already recorded.
func (p Pins) Add(name, version string) {
	version = strings.Trim(strings.TrimSpace(version), "\"'")
	if name == "" || version == "" {
		return
	}
	if !slices.Contains(p[name], version) {
		p[name] = append(p[name], version)
	}
}

// NPMVersion returns v without build metadata.
func NPMVersion(v string) string {
	v, _, _ = strings.Cut(v, "+")
	return v
}

// PinName normalizes a package name: an npm name as is, a Python
// distribution's as PEP 503 does (lower case, runs of -_. as one -).
func PinName(name string, python bool) string {
	if !python {
		return name
	}
	return strings.ToLower(pySeparators.ReplaceAllString(name, "-"))
}

// NPMLockPins reads package-lock.json / npm-shrinkwrap.json: "packages"
// keyed by install path (lockfile versions 2 and 3), or nested
// "dependencies" (version 1), with their integrity and install paths.
func NPMLockPins(src []byte, ps Pins, hs Hashes, lp *LockPathPins) {
	lp.Exact = true
	var lock struct {
		Packages map[string]struct {
			Name, Version, Integrity string
			Link                     bool
		}
		Dependencies map[string]json.RawMessage
	}
	if json.Unmarshal(src, &lock) != nil {
		return
	}

	hasPkg := false
	for key, p := range lock.Packages {
		i := strings.LastIndex("/"+key, "/node_modules/")
		if i < 0 {
			continue // the root, or a workspace member
		}
		hasPkg = true
		pkgName := key[i+len("node_modules/"):]
		cleanKey := path.Clean(key)
		if p.Link || p.Version == "" || (p.Name != "" && p.Name != pkgName) {
			// Workspace link or npm alias: block fallthrough to a parent
			// directory's entry and never match an unaliased install.
			lp.Set(cleanKey, "")
			continue
		}
		lp.Set(cleanKey, p.Version)
		lp.SetHash(cleanKey, p.Integrity)
		ps.Add(pkgName, p.Version)
		hs.Add(pkgName+"@"+p.Version, p.Integrity)
	}
	if hasPkg {
		return
	}

	var deps func(m map[string]json.RawMessage, prefix string, depth int)
	deps = func(m map[string]json.RawMessage, prefix string, depth int) {
		if depth > 50 {
			return
		}
		for name, raw := range m {
			var d struct {
				Version, Integrity string
				Dependencies       map[string]json.RawMessage
			}
			if json.Unmarshal(raw, &d) == nil {
				installPath := path.Join(prefix, "node_modules", name)
				if d.Version == "" || strings.HasPrefix(d.Version, "npm:") || strings.HasPrefix(d.Version, "file:") {
					lp.Set(installPath, "")
				} else {
					lp.Set(installPath, d.Version)
					lp.SetHash(installPath, d.Integrity)
					ps.Add(name, d.Version)
					hs.Add(name+"@"+d.Version, d.Integrity)
				}
				deps(d.Dependencies, installPath, depth+1)
			}
		}
	}
	deps(lock.Dependencies, "", 0)
}

// pnpmLock is the part of a pnpm-lock.yaml document that pins packages.
type pnpmLock struct {
	Importers pnpmMap[pnpmDeps]
	Packages  pnpmMap[pnpmPackage]
	Snapshots pnpmMap[pnpmPackage]

	// Without workspaces, versions 5 and 6 keep the only importer's
	// dependencies at the root.
	Root pnpmDeps `yaml:",inline"`

	// hasImporters is whether the document has importers or a root
	// dependency group, even an empty or null one.
	hasImporters bool
}

// pnpmPackage is an entry of a pnpm-lock.yaml's packages or snapshots.
type pnpmPackage struct {
	Resolution struct {
		Integrity string
	}
	Dependencies         pnpmMap[pnpmDep]
	OptionalDependencies pnpmMap[pnpmDep] `yaml:"optionalDependencies"`
}

// pnpmDeps are the dependency groups of a pnpm-lock.yaml importer.
type pnpmDeps struct {
	Dependencies         pnpmMap[pnpmDep]
	DevDependencies      pnpmMap[pnpmDep] `yaml:"devDependencies"`
	OptionalDependencies pnpmMap[pnpmDep] `yaml:"optionalDependencies"`
}

// pnpmDep is the version a pnpm-lock.yaml dependency resolves to, written
// as is, or in an importer from version 6 on, beside its specifier.
type pnpmDep struct {
	Version string
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *pnpmDep) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		d.Version = node.Value
		return nil
	}

	type fields pnpmDep // without this method
	return node.Decode((*fields)(d))
}

// pnpmMap is a map of a pnpm-lock.yaml. yaml/v3 compares every two keys of
// a map it decodes to find duplicates, which takes most of the time in a
// lockfile with thousands of packages. This looks each key up instead.
type pnpmMap[V any] map[string]V

// UnmarshalYAML implements yaml.Unmarshaler.
func (m *pnpmMap[V]) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: not a map", node.Line)
	}

	*m = make(pnpmMap[V], len(node.Content)/2)

	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if _, seen := (*m)[key.Value]; seen {
			return fmt.Errorf("line %d: duplicate key %q", key.Line, key.Value)
		}

		var v V
		if err := value.Decode(&v); err != nil {
			return err
		}
		(*m)[key.Value] = v
	}

	return nil
}

// PnpmLockPins reads pnpm-lock.yaml's packages, snapshots and importers:
// keys /name@version (version 6), name@version (9) or /name/version (5),
// with any peer suffix after ( or _; a package's resolution has its
// integrity, importers (or v5/v6 root dependencies) map each importer's
// direct node_modules path to its pinned version, and snapshots (v9) or
// packages (v5/v6) record each package's direct dependency edges. A file
// that isn't valid YAML, or not a lockfile's, or not plain (see
// isPlainYAML), pins nothing.
func PnpmLockPins(src []byte, ps Pins, hs Hashes, lp *LockPathPins) {
	docs, err := pnpmDocuments(src)
	if err != nil {
		return
	}

	pkgDeps, snapDeps := map[string]map[string]string{}, map[string]map[string]string{}

	for _, doc := range docs {
		addPnpmPackages(doc.Packages, pkgDeps, ps, hs)
		addPnpmPackages(doc.Snapshots, snapDeps, ps, nil)

		for dir, deps := range doc.Importers {
			deps.addPaths(path.Clean(dir), lp)
		}
		doc.Root.addPaths(".", lp)

		if doc.hasImporters {
			lp.HasImporters = true
		}
	}

	if len(snapDeps) > 0 {
		lp.PkgDeps = snapDeps
	} else if len(pkgDeps) > 0 {
		lp.PkgDeps = pkgDeps
	}
}

// pnpmDocuments decodes every YAML document of a pnpm-lock.yaml: pnpm can
// put one for its own dependencies before the project's.
func pnpmDocuments(src []byte) ([]pnpmLock, error) {
	var docs []pnpmLock
	dec := yaml.NewDecoder(bytes.NewReader(src))

	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}

		if !isPlainYAML(&node) {
			return nil, errors.New("pnpm-lock.yaml has an alias, a merge or a key that isn't a string")
		}

		var doc pnpmLock
		if err := node.Decode(&doc); err != nil {
			return nil, err
		}
		doc.hasImporters = hasPnpmImporters(&node)

		docs = append(docs, doc)
	}
}

// isPlainYAML reports whether node is free of the YAML pnpmMap doesn't
// handle: aliases, as it gets around yaml/v3's limit on what they expand
// to, merges (<<), and keys that are null, a list or a map. Quoted, null
// and << are ordinary keys.
func isPlainYAML(node *yaml.Node) bool {
	if node.Kind == yaml.AliasNode {
		return false
	}

	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			tag := child.ShortTag()
			if child.Kind != yaml.ScalarNode || tag == "!!null" || tag == "!!merge" {
				return false
			}
		}

		if !isPlainYAML(child) {
			return false
		}
	}

	return true
}

// hasPnpmImporters reports whether a pnpm-lock.yaml document has importers
// or a root dependency group, whatever its value: a decoded map doesn't
// tell a null one from none.
func hasPnpmImporters(doc *yaml.Node) bool {
	for _, root := range doc.Content {
		for i := 0; i < len(root.Content); i += 2 {
			switch root.Content[i].Value {
			case "importers", "dependencies", "devDependencies", "optionalDependencies":
				return true
			}
		}
	}

	return false
}

// addPnpmPackages records the pins of pkgs, their integrity in hs unless
// it is nil, and their dependency edges in edges.
func addPnpmPackages(pkgs map[string]pnpmPackage, edges map[string]map[string]string, ps Pins, hs Hashes) {
	// Sorted, so a package's hashes come in the same order every time.
	for _, key := range slices.Sorted(maps.Keys(pkgs)) {
		name, version, ok := pnpmKey(key)
		if !ok {
			continue
		}

		pkg := pkgs[key]
		ps.Add(name, version)
		if hs != nil {
			hs.Add(name+"@"+version, pkg.Resolution.Integrity)
		}

		deps := map[string]string{}
		for _, group := range []map[string]pnpmDep{pkg.Dependencies, pkg.OptionalDependencies} {
			for dep, d := range group {
				v := cleanPnpmImporterVersion(d.Version)
				if prev, seen := deps[dep]; seen && prev != v {
					v = ""
				}
				deps[dep] = v
			}
		}
		mergePnpmDeps(edges, name+"@"+NPMVersion(version), deps)
	}
}

// addPaths records the install path of each dependency of the importer in
// dir.
func (g pnpmDeps) addPaths(dir string, lp *LockPathPins) {
	for _, group := range []map[string]pnpmDep{g.Dependencies, g.DevDependencies, g.OptionalDependencies} {
		for name, d := range group {
			if d.Version != "" {
				lp.Set(path.Join(dir, "node_modules", name), cleanPnpmImporterVersion(d.Version))
			}
		}
	}
}

// mergePnpmDeps merges one snapshot/package entry's dependency map into
// dst[pkgKey]; any dependency whose version differs across snapshots of
// the same package@version (or is absent from one) is marked "" (unknown).
func mergePnpmDeps(dst map[string]map[string]string, pkgKey string, deps map[string]string) {
	prev, seen := dst[pkgKey]
	if !seen {
		dst[pkgKey] = deps
		return
	}
	for k, pv := range prev {
		if nv, ok := deps[k]; !ok || nv != pv {
			prev[k] = ""
		}
	}
	for k := range deps {
		if _, ok := prev[k]; !ok {
			prev[k] = ""
		}
	}
}

// cleanPnpmImporterVersion extracts a plain registry version from a pnpm
// importer's version field, stripping peer suffixes; returns "" for
// aliases, links, or workspace/file/URL references.
func cleanPnpmImporterVersion(raw string) string {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, ":") {
		return ""
	}
	v, _, _ := strings.Cut(raw, "(")
	v, _, _ = strings.Cut(v, "_")
	if strings.Contains(v, "@") {
		return ""
	}
	return v
}

// pnpmKey splits a pnpm-lock.yaml package key into name and version.
func pnpmKey(key string) (string, string, bool) {
	key = strings.Trim(key, "'\"")
	key, _, _ = strings.Cut(key, "(")
	slash := strings.HasPrefix(key, "/")
	key = strings.TrimPrefix(key, "/")

	// Version 5: /name/version_peers, the peers' versions after an @.
	if slash {
		segs := strings.Split(key, "/")
		n := 1
		if strings.HasPrefix(key, "@") {
			n = 2
		}
		if len(segs) == n+1 && segs[n] != "" && segs[n][0] >= '0' && segs[n][0] <= '9' {
			version, _, _ := strings.Cut(segs[n], "_")
			return strings.Join(segs[:n], "/"), version, true
		}
	}

	if i := strings.LastIndex(key, "@"); i > 0 {
		return key[:i], key[i+1:], true
	}
	return "", "", false
}

// YarnLockPins reads yarn.lock: entries headed by the specs they resolve
// ("zod@^3.22.0", "zod@npm:^3.22.0":), each with a version line (version
// "3.22.4", or version: 3.22.4 from yarn 2 on), and its hash: yarn 1's
// integrity line, or from yarn 2 on a checksum line, of yarn's own zip of
// the package, kept as yarn:<checksum>. Aliased specs (alias@npm:real@^1)
// are not recorded as pins for the alias name.
func YarnLockPins(src []byte, ps Pins, hs Hashes) {
	var names []string
	version, resolution, pendingKey := "", "", ""
	fieldIndent := 0
	var entryHashes []string
	apply := func(key, val string) {
		switch key {
		case "version", "version:":
			version = val
		case "resolution:":
			resolution, _ = yarnSpecSplit(val)
		case "integrity", "integrity:":
			if val != "" {
				entryHashes = append(entryHashes, val)
			}
		case "checksum:":
			if val != "" {
				entryHashes = append(entryHashes, "yarn:"+val)
			}
		}
	}
	flush := func() {
		if version != "" {
			for _, n := range names {
				if resolution != "" && resolution != n {
					continue
				}
				ps.Add(n, version)
				for _, h := range entryHashes {
					hs.Add(n+"@"+version, h)
				}
			}
		}
		names, version, resolution, pendingKey, fieldIndent, entryHashes = nil, "", "", "", 0, nil
	}
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		in := len(line) - len(strings.TrimLeft(line, " \t"))
		if in == 0 {
			flush()
			names = yarnPinNames(line)
			continue
		}
		if fieldIndent == 0 {
			fieldIndent = in
		}
		if in > fieldIndent {
			if pendingKey != "" {
				apply(pendingKey, unquoteYarn(trimmed))
				pendingKey = ""
			}
			// A field's own entries, such as dependencies': one named
			// version or integrity isn't the package's.
			continue
		}
		pendingKey = ""
		if in != fieldIndent {
			continue
		}
		var key, val string
		if i := strings.IndexAny(trimmed, " \t"); i < 0 {
			key = trimmed
		} else {
			key, val = trimmed[:i], unquoteYarn(trimmed[i+1:])
		}
		if val == "" {
			if key == "version:" || key == "resolution:" || key == "integrity:" || key == "checksum:" {
				pendingKey = key
			}
			continue
		}
		apply(key, val)
	}
	flush()
}

// unquoteYarn unquotes a yarn.lock / YAML scalar value (double-quoted,
// single-quoted, or unquoted with an optional trailing # comment).
func unquoteYarn(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if s[0] == '"' {
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' {
				i++
				continue
			}
			if s[i] == '"' {
				if u, err := strconv.Unquote(s[:i+1]); err == nil {
					return u
				}
				return s[1:i]
			}
		}
		return strings.Trim(s, "\"")
	}
	if s[0] == '\'' {
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				return strings.ReplaceAll(s[1:i], "''", "'")
			}
		}
		return strings.Trim(s, "'")
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

// yarnSpecSplit splits a yarn descriptor into its package name and
// range/protocol tail (first @ after any leading @).
func yarnSpecSplit(spec string) (name, rest string) {
	i := strings.Index(spec, "@")
	if strings.HasPrefix(spec, "@") {
		if j := strings.Index(spec[1:], "@"); j > 0 {
			i = j + 1
		} else {
			i = -1
		}
	}
	if i <= 0 {
		return "", ""
	}
	return spec[:i], spec[i+1:]
}

// yarnAliasTarget returns the target package name when rangePart is an
// npm: or patch: alias (e.g. "npm:real@^1.0.0", "npm:@scope/real@^1",
// "patch:real@npm%3A1.0.0#..."), or "" otherwise.
func yarnAliasTarget(rangePart string) string {
	if rest, ok := strings.CutPrefix(rangePart, "npm:"); ok {
		target, _ := yarnSpecSplit(rest)
		return target
	}
	if rest, ok := strings.CutPrefix(rangePart, "patch:"); ok {
		before, _, _ := strings.Cut(rest, "#")
		target, _ := yarnSpecSplit(before)
		return target
	}
	return ""
}

// yarnPinNames returns the non-aliased package names of a yarn.lock
// entry's header, for pinning and hash resolution.
func yarnPinNames(header string) []string {
	header = stripUnquotedComment(strings.TrimSpace(header))
	var out []string
	for spec := range strings.SplitSeq(strings.TrimSuffix(header, ":"), ",") {
		spec = strings.Trim(strings.TrimSpace(spec), "\"'")
		name, rest := yarnSpecSplit(spec)
		if name == "" {
			continue
		}
		if target := yarnAliasTarget(rest); target != "" && target != name {
			continue
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// YarnHeaderNames returns the package names of a yarn.lock entry's header
// (including both alias and target names, for doc-stripping).
func YarnHeaderNames(header string) []string {
	header = stripUnquotedComment(strings.TrimSpace(header))
	var out []string
	for spec := range strings.SplitSeq(strings.TrimSuffix(header, ":"), ",") {
		spec = strings.Trim(strings.TrimSpace(spec), "\"'")
		name, rest := yarnSpecSplit(spec)
		if name == "" {
			continue
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
		if target := yarnAliasTarget(rest); target != "" && !slices.Contains(out, target) {
			out = append(out, target)
		}
	}
	return out
}

// stripUnquotedComment removes a trailing YAML # comment outside quotes.
func stripUnquotedComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '"' && c == '\\':
			i++
		case quote == '\'' && c == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

// bunWorkspace maps a bun.lock packages key prefix (the workspace's
// package name, or its directory when unnamed) to the workspace's
// directory relative to the lockfile.
type bunWorkspace struct {
	key, dir string
}

// BunLockPins reads bun.lock (JSON with trailing commas): "packages",
// each an array whose first element is name@version and whose last, for
// a registry package, its integrity, and maps each key to its install
// path.
func BunLockPins(src []byte, ps Pins, hs Hashes, lp *LockPathPins) {
	lp.Exact = true
	var lock struct {
		Workspaces map[string]struct {
			Name string
		}
		Packages map[string][]json.RawMessage
	}
	if json.Unmarshal(StripJSONC(src), &lock) != nil {
		return
	}
	wsByKey := map[string]string{}
	wsAmbiguous := map[string]bool{}
	for dir, ws := range lock.Workspaces {
		dir = path.Clean(dir)
		if dir == "" || dir == "." {
			continue
		}
		key := ws.Name
		if key == "" {
			key = dir
		}
		if prev, seen := wsByKey[key]; seen && prev != dir {
			wsAmbiguous[key] = true
			delete(wsByKey, key)
			continue
		}
		if !wsAmbiguous[key] {
			wsByKey[key] = dir
		}
	}
	var workspaces []bunWorkspace
	for k, d := range wsByKey {
		workspaces = append(workspaces, bunWorkspace{key: k, dir: d})
	}
	// Longest prefix first so nested workspace prefixes match before
	// shorter ones.
	slices.SortFunc(workspaces, func(a, b bunWorkspace) int { return len(b.key) - len(a.key) })

	for key, p := range lock.Packages {
		var id string
		if len(p) == 0 || json.Unmarshal(p[0], &id) != nil {
			continue
		}
		installPath, lastSeg := bunInstallPath(key, workspaces, wsAmbiguous)
		if i := strings.LastIndex(id, "@"); i > 0 {
			name, version := id[:i], id[i+1:]
			ps.Add(name, version)
			var integrity string
			if len(p) > 1 && json.Unmarshal(p[len(p)-1], &integrity) == nil && strings.HasPrefix(integrity, "sha") {
				hs.Add(id, integrity)
			} else {
				integrity = ""
			}
			if installPath != "" {
				if lastSeg != name || strings.Contains(version, ":") {
					lp.Set(installPath, "")
				} else {
					lp.Set(installPath, version)
					lp.SetHash(installPath, integrity)
				}
			}
		}
	}
}

// bunInstallPath converts a bun.lock packages key ("zod", "@scope/a/zod",
// "@acme/web/zod") to its node_modules install path relative to the
// lockfile, and returns the final package segment.
func bunInstallPath(key string, workspaces []bunWorkspace, ambiguous map[string]bool) (string, string) {
	for ambig := range ambiguous {
		if strings.HasPrefix(key, ambig+"/") {
			return "", ""
		}
	}
	prefix, rest := "", key
	for _, ws := range workspaces {
		if r, ok := strings.CutPrefix(key, ws.key+"/"); ok {
			prefix, rest = ws.dir, r
			break
		}
	}
	parts := strings.Split(rest, "/")
	var segs []string
	for i := 0; i < len(parts); i++ {
		if strings.HasPrefix(parts[i], "@") && i+1 < len(parts) {
			segs = append(segs, parts[i]+"/"+parts[i+1])
			i++
		} else if parts[i] != "" {
			segs = append(segs, parts[i])
		}
	}
	if len(segs) == 0 {
		return "", ""
	}
	install := "node_modules/" + strings.Join(segs, "/node_modules/")
	if prefix != "" {
		install = prefix + "/" + install
	}
	return path.Clean(install), segs[len(segs)-1]
}

// TOMLLockPins reads uv.lock, poetry.lock and pdm.lock: [[package]]
// tables, each with a name, a version and its files' hashes (uv's sdist
// and wheels, poetry's and pdm's files). Older poetry and pdm versions list
// the files under [metadata.files] instead, by name or by "name version";
// one listed by name alone is left out if several versions of that package
// are pinned. A lockfile that doesn't decode pins nothing.
//
// It returns the pins, as "name==version", that an entry takes from
// elsewhere than a package index, such as a git repository, a URL or a path:
// a package an index has by that name and version may be another one.
func TOMLLockPins(src []byte, ps Pins, hs Hashes) (offIndex map[string]bool) {
	type file struct {
		Hash string `toml:"hash"`
	}
	var lock struct {
		Package []struct {
			Name    string `toml:"name"`
			Version string `toml:"version"`
			Sdist   file   `toml:"sdist"`
			Wheels  []file `toml:"wheels"`
			Files   []file `toml:"files"`

			// Source is uv's and poetry's; PDM has the others instead.
			Source any `toml:"source"`
			Path   any `toml:"path"`
			URL    any `toml:"url"`
			Git    any `toml:"git"`
			Hg     any `toml:"hg"`
			Svn    any `toml:"svn"`
			Bzr    any `toml:"bzr"`
		} `toml:"package"`
		Metadata struct {
			Files map[string][]file `toml:"files"`
		} `toml:"metadata"`
	}
	if toml.Unmarshal(src, &lock) != nil {
		return nil
	}

	offIndex = map[string]bool{}
	addHashes := func(name, version string, files []file) {
		for _, f := range files {
			if PyHash.MatchString(f.Hash) {
				hs.Add(name+"=="+version, f.Hash)
			}
		}
	}

	for _, p := range lock.Package {
		if p.Name == "" || p.Version == "" {
			continue
		}

		name := PinName(p.Name, true)
		ps.Add(name, p.Version)
		addHashes(name, p.Version, slices.Concat([]file{p.Sdist}, p.Wheels, p.Files))

		pdmSource := cmp.Or(p.Path, p.URL, p.Git, p.Hg, p.Svn, p.Bzr)
		if pdmSource != nil || !isIndexSource(p.Source) {
			offIndex[name+"=="+p.Version] = true
		}
	}

	for key, files := range lock.Metadata.Files {
		name, version, versioned := strings.Cut(key, " ")
		name = PinName(name, true)
		if !versioned && len(ps[name]) == 1 {
			version = ps[name][0]
		}
		if slices.Contains(ps[name], version) {
			addHashes(name, version, files)
		}
	}
	return offIndex
}

// isIndexSource reports whether source, of a uv.lock or poetry.lock entry,
// is a package index: none (poetry's PyPI), uv's { registry = "…" } or
// poetry's type "legacy". One of any other form isn't known to be.
func isIndexSource(source any) bool {
	if source == nil {
		return true
	}

	m, _ := source.(map[string]any)
	_, registry := m["registry"]
	return registry || m["type"] == "legacy"
}

// PipfileLockPins reads Pipfile.lock: "default" and "develop", each
// version ==-pinned.
func PipfileLockPins(src []byte, ps Pins, hs Hashes) {
	var lock map[string]json.RawMessage
	if json.Unmarshal(src, &lock) != nil {
		return
	}
	for _, section := range []string{"default", "develop"} {
		var pkgs map[string]struct {
			Version string
			Hashes  []string
		}
		if json.Unmarshal(lock[section], &pkgs) != nil {
			continue
		}
		for name, p := range pkgs {
			if v, ok := strings.CutPrefix(p.Version, "=="); ok {
				ps.Add(PinName(name, true), v)
				for _, h := range p.Hashes {
					hs.Add(PinName(name, true)+"=="+v, h)
				}
			}
		}
	}
}

// RequirementsPins reads a requirements.txt's == pins, and their
// --hash options (pip-compile --generate-hashes), on continued lines too.
// A pin with an environment marker applies only to some environments, and
// which one the reader's is isn't known: its version is recorded as "",
// without its hashes, so that the name doesn't look pinned at just the
// version another line or file gives it.
func RequirementsPins(src []byte, ps Pins, hs Hashes) {
	joined := strings.ReplaceAll(strings.ReplaceAll(string(src), "\r\n", "\n"), "\\\n", "")
	for line := range strings.SplitSeq(joined, "\n") {
		line = strings.TrimSpace(requirementComment.ReplaceAllString(line, ""))
		if line == "" {
			continue
		}
		spec := line
		if loc := requirementOption.FindStringIndex(spec); loc != nil {
			spec = spec[:loc[0]]
		}
		if m := requirement.FindStringSubmatch(strings.TrimSpace(spec)); m != nil {
			name, version, marker := PinName(m[1], true), m[2]+m[3], m[4]
			if marker != "" {
				if !slices.Contains(ps[name], "") {
					ps[name] = append(ps[name], "")
				}
				continue
			}

			ps.Add(name, version)
			for _, h := range requirementHashes(line) {
				hs.Add(name+"=="+version, h)
			}
		}
	}
}

// requirementHashes returns the sha256 hashes from --hash options in line.
func requirementHashes(line string) []string {
	fields := strings.Fields(line)
	var out []string
	for i := 0; i < len(fields); i++ {
		var val string
		switch {
		case strings.HasPrefix(fields[i], "--hash="):
			val = strings.TrimPrefix(fields[i], "--hash=")
		case fields[i] == "--hash" && i+1 < len(fields):
			i++
			val = fields[i]
		default:
			continue
		}
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if PyHash.MatchString(val) {
			out = append(out, val)
		}
	}
	return out
}
