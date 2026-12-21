package manifest

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	// PyHash is a Python distribution file's hash as a lockfile records it:
	// sha256:….
	PyHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

	// pnpmIntegrity is a pnpm-lock.yaml resolution's integrity.
	pnpmIntegrity = regexp.MustCompile(`\bintegrity:\s*(?:"([^"]+)"|'([^']+)'|([^,}\s]+))`)

	// pySeparators is a run of the separators PEP 503 treats as one when it
	// normalizes a distribution's name.
	pySeparators = regexp.MustCompile(`[-_.]+`)

	// tomlHash is a file's hash in a TOML lockfile.
	tomlHash = regexp.MustCompile(`\bhash\s*=\s*"(sha256:[0-9a-f]{64})"`)

	// requirement is a requirements line pinned with == or ===: name, any
	// extras, the version, and an optional environment marker.
	requirement = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*===?\s*([A-Za-z0-9.+!_-]+)\s*(?:;.*)?$`)

	// requirementComment is a requirements line's trailing # comment.
	requirementComment = regexp.MustCompile(`(?:^|\s+)#.*$`)

	// requirementOption is where a requirements line's pip options begin:
	// --hash and the other -- options, or -C.
	requirementOption = regexp.MustCompile(`\s+(?:--|-C(?:\s|=|$))`)
)

// Pins maps a package name, as normalized for its ecosystem (see
// PinName), to the versions a lockfile pins for it.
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

// PnpmLockPins reads pnpm-lock.yaml's packages, snapshots and importers:
// keys /name@version (version 6), name@version (9) or /name/version (5),
// with any peer suffix after ( or _; a package's resolution line has its
// integrity, importers (or v5/v6 root dependencies) map each importer's
// direct node_modules path to its pinned version, and snapshots (v9) or
// packages (v5/v6) record each package's direct dependency edges.
func PnpmLockPins(src []byte, ps Pins, hs Hashes, lp *LockPathPins) {
	section, key, curPkgKey := "", "", ""
	var curDeps map[string]string
	pkgDeps, snapDeps := map[string]map[string]string{}, map[string]map[string]string{}
	importer, depGroup, depPkg := "", "", ""
	pkgIndent, pkgSubIndent, importerIndent, depGroupIndent, depPkgIndent := 0, 0, 0, 0, 0
	pkgSub := ""
	flushPkg := func() {
		if curPkgKey != "" && curDeps != nil {
			switch section {
			case "snapshots":
				mergePnpmDeps(snapDeps, curPkgKey, curDeps)
			case "packages":
				mergePnpmDeps(pkgDeps, curPkgKey, curDeps)
			}
		}
		key, curPkgKey, curDeps, pkgSub, pkgSubIndent = "", "", nil, "", 0
	}
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		in := len(line) - len(strings.TrimLeft(line, " \t"))
		if in == 0 {
			flushPkg()
			k, _, ok := splitYAMLMapping(trimmed)
			if ok {
				section = unquoteYAMLKey(k)
			} else {
				section = unquoteYAMLKey(strings.TrimSuffix(trimmed, ":"))
			}
			importer, depGroup, depPkg = "", "", ""
			pkgIndent, importerIndent, depGroupIndent, depPkgIndent = 0, 0, 0, 0
			if section == "importers" {
				lp.HasImporters = true
			}
			if isPnpmDepGroup(section) {
				lp.HasImporters = true
				importer, depGroup, depGroupIndent = ".", section, 0
			}
			continue
		}

		switch section {
		case "packages", "snapshots":
			if pkgIndent == 0 {
				pkgIndent = in
			}
			if in > pkgIndent {
				if section == "packages" && key != "" {
					if m := pnpmIntegrity.FindStringSubmatch(line); m != nil {
						val := m[1]
						if val == "" {
							val = m[2]
						}
						if val == "" {
							val = m[3]
						}
						hs.Add(key, val)
					}
				}
				if curDeps != nil {
					if pkgSubIndent == 0 || in <= pkgSubIndent {
						k, _, ok := splitYAMLMapping(trimmed)
						sub := unquoteYAMLKey(k)
						if ok && (sub == "dependencies" || sub == "optionalDependencies") {
							pkgSub, pkgSubIndent = sub, in
						} else {
							pkgSub, pkgSubIndent = "", in
						}
					} else if pkgSub != "" {
						if k, v, ok := splitYAMLMapping(trimmed); ok {
							depName := unquoteYAMLKey(k)
							depVer := cleanPnpmImporterVersion(unquoteYarn(v))
							if prev, seen := curDeps[depName]; seen && prev != depVer {
								curDeps[depName] = ""
							} else {
								curDeps[depName] = depVer
							}
						}
					}
				}
				continue
			}
			flushPkg()
			if in != pkgIndent {
				continue
			}
			k, _, ok := splitYAMLMapping(trimmed)
			if !ok {
				continue
			}
			if name, version, ok := pnpmKey(k); ok {
				ps.Add(name, version)
				key = name + "@" + version
				curPkgKey = name + "@" + NPMVersion(version)
				curDeps = map[string]string{}
			}

		case "importers":
			if importerIndent == 0 {
				importerIndent = in
			}
			if in == importerIndent {
				k, _, ok := splitYAMLMapping(trimmed)
				if ok {
					importer = path.Clean(unquoteYAMLKey(k))
				} else {
					importer = ""
				}
				depGroup, depPkg = "", ""
				depGroupIndent, depPkgIndent = 0, 0
				continue
			}
			if importer == "" {
				continue
			}
			if depGroupIndent == 0 || in <= depGroupIndent {
				k, _, ok := splitYAMLMapping(trimmed)
				if ok && isPnpmDepGroup(unquoteYAMLKey(k)) {
					depGroup, depGroupIndent = unquoteYAMLKey(k), in
				} else {
					depGroup, depGroupIndent = "", in
				}
				depPkg, depPkgIndent = "", 0
				continue
			}
			fallthrough

		case "dependencies", "devDependencies", "optionalDependencies":
			if depGroup == "" {
				continue
			}
			if depPkgIndent == 0 || in <= depPkgIndent {
				k, v, ok := splitYAMLMapping(trimmed)
				if !ok {
					continue
				}
				depPkg, depPkgIndent = unquoteYAMLKey(k), in
				if v = unquoteYarn(v); v != "" {
					// pnpm v5: version directly on the dependency's line.
					lp.Set(path.Join(importer, "node_modules", depPkg), cleanPnpmImporterVersion(v))
					depPkg = ""
				}
				continue
			}
			if depPkg == "" {
				continue
			}
			k, v, ok := splitYAMLMapping(trimmed)
			if ok && unquoteYAMLKey(k) == "version" {
				if v = unquoteYarn(v); v != "" {
					lp.Set(path.Join(importer, "node_modules", depPkg), cleanPnpmImporterVersion(v))
				}
			}
		}
	}
	flushPkg()
	if len(snapDeps) > 0 {
		lp.PkgDeps = snapDeps
	} else if len(pkgDeps) > 0 {
		lp.PkgDeps = pkgDeps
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

// isPnpmDepGroup reports whether s is the key of a dependency group of a
// pnpm-lock.yaml importer.
func isPnpmDepGroup(s string) bool {
	return s == "dependencies" || s == "devDependencies" || s == "optionalDependencies"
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

// splitYAMLMapping splits a YAML mapping line "key: val" (or "key:")
// respecting single- and double-quoted keys.
func splitYAMLMapping(s string) (key, val string, ok bool) {
	if s == "" {
		return "", "", false
	}
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		for i := 1; i < len(s); i++ {
			if q == '"' && s[i] == '\\' {
				i++
				continue
			}
			if s[i] == q {
				if q == '\'' && i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				rest := strings.TrimLeft(s[i+1:], " \t")
				if strings.HasPrefix(rest, ":") && (len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t') {
					return s[:i+1], strings.TrimSpace(rest[1:]), true
				}
				return "", "", false
			}
		}
		return "", "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

// unquoteYAMLKey unquotes a single- or double-quoted YAML key.
func unquoteYAMLKey(k string) string {
	k = strings.TrimSpace(k)
	if len(k) >= 2 && k[0] == '"' && k[len(k)-1] == '"' {
		if u, err := strconv.Unquote(k); err == nil {
			return u
		}
		return k[1 : len(k)-1]
	}
	if len(k) >= 2 && k[0] == '\'' && k[len(k)-1] == '\'' {
		return strings.ReplaceAll(k[1:len(k)-1], "''", "'")
	}
	return k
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
// and wheels, poetry's and pdm's files).
func TOMLLockPins(src []byte, ps Pins, hs Hashes) {
	in := false
	name, version := "", ""
	var fileHashes []string
	flush := func() {
		if name != "" {
			ps.Add(PinName(name, true), version)
			for _, h := range fileHashes {
				hs.Add(PinName(name, true)+"=="+version, h)
			}
		}
		name, version, fileHashes = "", "", nil
	}
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "[[package]]":
			flush()
			in = true
		case strings.HasPrefix(line, "["):
			flush()
			in = false
		case in:
			for _, m := range tomlHash.FindAllStringSubmatch(line, -1) {
				fileHashes = append(fileHashes, m[1])
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "name":
				name = strings.Trim(strings.TrimSpace(v), "\"'")
			case "version":
				version = strings.Trim(strings.TrimSpace(v), "\"'")
			}
		}
	}
	flush()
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
			ps.Add(PinName(m[1], true), m[2])
			for _, h := range requirementHashes(line) {
				hs.Add(PinName(m[1], true)+"=="+m[2], h)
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
