package enclosing

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Lockfiles: which versions of npm and Python packages the head of the
// change pins. Library code read from node_modules or a Python
// environment is shown only for a version the nearest lockfile pins: what
// is installed may be another commit's.

// npmLockfiles and pyLockfiles are the lockfiles looked for, in order, in
// each directory from a file's up to the repository's root. Python's
// requirements files come after them (see requirementsPinned).
var (
	npmLockfiles = []string{"npm-shrinkwrap.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"}
	pyLockfiles  = []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock"}
)

// dependencyFiles are the files whose added lines name packages the change
// adds or re-pins: lockfiles and manifests, and requirements files (see
// isRequirements).
var dependencyFiles = set(append(append([]string{"package.json", "pyproject.toml", "Pipfile", "setup.cfg", "setup.py", "Cargo.toml", "Cargo.lock"}, npmLockfiles...), pyLockfiles...)...)

// isDependencyFile reports whether p is a lockfile, a manifest or a
// requirements file.
func isDependencyFile(p string) bool {
	return dependencyFiles[path.Base(p)] || isRequirements(p)
}

// isRequirements reports whether p is a pip requirements file:
// requirements.txt, requirements-dev.txt, dev-requirements.txt, or any
// .txt in a requirements directory.
func isRequirements(p string) bool {
	if path.Ext(p) != ".txt" {
		return false
	}
	return strings.Contains(path.Base(p), "requirements") || path.Base(path.Dir(p)) == "requirements"
}

// pins maps a package name, as normalized for its ecosystem (see
// pinName), to the versions a lockfile pins for it.
type pins map[string][]string

// hashes maps a package at a version, "name@version" for npm and
// "name==version" for Python (name normalized, see pinName), to the
// integrity hashes a lockfile records for it: npm's tarball integrity
// (sha512-…), a Python distribution's files' sha256:….
type hashes map[string][]string

// lockPathPins holds the install-path and dependency-graph pins an npm
// lockfile records:
//   - paths maps a node_modules install path relative to the lockfile's
//     directory ("node_modules/zod", "node_modules/a/node_modules/zod",
//     "apps/web/node_modules/zod") to its pinned version ("" when the
//     entry is an alias, link, or conflicting).
//   - exact is true when paths lists every installed node_modules path
//     (package-lock.json, npm-shrinkwrap.json, bun.lock).
//   - hasImporters is true for pnpm-lock.yaml files that declare
//     importers or root dependency groups: an importer path absent from
//     paths is rejected rather than falling back to another importer.
//   - pathHashes maps an install path to the integrity hashes recorded
//     for that entry (package-lock.json, npm-shrinkwrap.json, bun.lock):
//     the same version can come from another registry with another
//     artifact, so a path's hashes, not its version's, say what to fetch.
//   - pkgDeps maps "parent@version" to each direct dependency's pinned
//     version ("" when snapshots disagree or it is an alias/link), for
//     pnpm dependency-to-dependency lookups.
type lockPathPins struct {
	paths        map[string]string
	pathHashes   hashes
	pkgDeps      map[string]map[string]string
	exact        bool
	hasImporters bool
}

func (lp *lockPathPins) set(installPath, version string) {
	if lp.paths == nil {
		lp.paths = map[string]string{}
	}
	version = strings.Trim(strings.TrimSpace(version), "\"'")
	if prev, seen := lp.paths[installPath]; seen && prev != version {
		lp.paths[installPath] = ""
		return
	}
	lp.paths[installPath] = version
}

// setHash records integrity hashes for the entry at installPath.
func (lp *lockPathPins) setHash(installPath, integrity string) {
	if lp.pathHashes == nil {
		lp.pathHashes = hashes{}
	}
	lp.pathHashes.add(installPath, integrity)
}

func (h hashes) add(key, hash string) {
	for f := range strings.FieldsSeq(strings.Trim(strings.TrimSpace(hash), "\"'")) {
		if !slices.Contains(h[key], f) {
			h[key] = append(h[key], f)
		}
	}
}

func (p pins) add(name, version string) {
	version = strings.Trim(strings.TrimSpace(version), "\"'")
	if name == "" || version == "" {
		return
	}
	if !slices.Contains(p[name], version) {
		p[name] = append(p[name], version)
	}
}

// pinned reports whether the lockfile nearest above the file from pins
// name (an npm package, or a Python distribution when python) at version.
// No lockfile, or one that can't be read, pins nothing.
func (l *libraryLookup) pinned(from, name, version string, python bool) bool {
	vs := l.pinVersions(from, name, python)
	if python {
		return slices.Contains(vs, version)
	}
	// Semver build metadata (1.0.0+abc) isn't part of the version.
	return slices.ContainsFunc(vs, func(v string) bool { return npmVersion(v) == npmVersion(version) })
}

// npmPinned reports whether the npm lockfile nearest above from pins the
// package name, resolved from startDir to the repository-relative install
// path installRel, at version. fromPkg is "name@version" when resolving
// from another installed package (npmFromPackage), or "" from source code
// (npmInstalled).
//
// For path-keyed lockfiles (package-lock.json, npm-shrinkwrap.json,
// bun.lock) the entry resolved for startDir must match installRel and
// version. For pnpm-lock.yaml, source lookups match importers when
// present and package-to-package lookups match the importing package's
// snapshot/package dependency edge. Otherwise (yarn.lock, or a minimal
// pnpm lockfile without importers) only a uniquely pinned version passes
// — when several versions exist and the install path can't be told, the
// answer is unknown (false).
func (l *libraryLookup) npmPinned(from, startDir, installRel, fromPkg, name, version string) bool {
	matched := false
	l.nearestPins(from, false, []string{name}, func(lockPath string, ps pins) bool {
		lockDir := path.Dir(lockPath)
		lp := l.lockPaths[lockPath]
		// Every resolved package must sit inside the lockfile's own
		// directory tree: an unrelated install above lockDir isn't
		// governed by this lockfile.
		if _, inLock := relUnder(lockDir, installRel); !inLock {
			return true
		}

		// pnpm package-to-package lookup (e.g. inside .pnpm virtual store):
		// verify the importing package's own dependency edge in snapshots /
		// packages rather than falling back to any global pin.
		if !lp.exact && fromPkg != "" && len(lp.pkgDeps) > 0 {
			if deps, ok := lp.pkgDeps[fromPkg]; ok {
				if v, hasEdge := deps[name]; hasEdge && v != "" {
					matched = npmVersion(v) == npmVersion(version)
				}
			}
			return true
		}

		if lp.exact || lp.hasImporters {
			if relStart, startInLock := relUnder(lockDir, startDir); startInLock {
				for d := relStart; ; d = path.Dir(d) {
					if path.Base(d) != "node_modules" {
						candKey := path.Join(d, "node_modules", name)
						if v, ok := lp.paths[candKey]; ok {
							if v == "" {
								return true
							}
							expected := path.Join(lockDir, candKey)
							matched = installRel == expected && npmVersion(v) == npmVersion(version)
							return true
						}
					}
					if d == "." || d == "/" {
						break
					}
				}
			}
			return true
		}

		// Lockfile without install paths or importers (yarn.lock, or a
		// minimal pnpm lockfile with only packages:): accept only when
		// one version of name is pinned anywhere in the lockfile.
		var unique string
		for _, v := range ps[name] {
			nv := npmVersion(v)
			if unique == "" {
				unique = nv
			} else if unique != nv {
				return true // ambiguous
			}
		}
		matched = unique != "" && unique == npmVersion(version)
		return true
	})
	return matched
}

// npmTarget is where and at what an npm package a want resolves to
// should be installed: dir, the repository-relative directory whose
// node_modules holds it ("." for the repository root, or a subproject /
// workspace such as "apps/web"); version, the lockfile's pin for it; and
// hashes, the integrity hashes recorded for that entry.
type npmTarget struct {
	dir, version string
	hashes       []string
}

// npmInstallDir returns where the nearest lockfile installs w, at the
// version and with the hashes of the entry its resolution path reaches
// (so npmInstalled / npmPinned will validate it): for path-keyed
// lockfiles the install path, for pnpm the importer or the importing
// package's dependency edge. A lockfile without either (yarn.lock, a
// minimal pnpm lockfile) installs at its own directory, only when it pins
// one version of w's name. ok is false when the lockfile doesn't pin w
// along its resolution path, or the version can't be told.
func (l *libraryLookup) npmInstallDir(w libraryWant) (npmTarget, bool) {
	var t npmTarget
	ok := false
	startDir := w.startDir
	if startDir == "" {
		startDir = path.Dir(w.from)
	}
	l.nearestPins(w.from, false, []string{w.name}, func(lockPath string, ps pins) bool {
		lockDir := path.Dir(lockPath)
		lp := l.lockPaths[lockPath]
		// versionHashes are the hashes the lockfile records for name at v,
		// exactly as pinned: for entries without their own. Build metadata
		// (1.2.3+a, 1.2.3+b) tells artifacts apart, though the request
		// leaves it out.
		versionHashes := func(v string) []string {
			return slices.Clone(l.lockHashes[lockPath][w.name+"@"+v])
		}

		if !lp.exact && w.fromPkg != "" && len(lp.pkgDeps) > 0 {
			if deps, has := lp.pkgDeps[w.fromPkg]; has {
				if v, hasEdge := deps[w.name]; hasEdge && v != "" {
					t, ok = npmTarget{dir: lockDir, version: v, hashes: versionHashes(v)}, true
				}
			}
			return true
		}

		if lp.exact || lp.hasImporters {
			if relStart, inLock := relUnder(lockDir, startDir); inLock {
				for d := relStart; ; d = path.Dir(d) {
					if path.Base(d) != "node_modules" {
						candKey := path.Join(d, "node_modules", w.name)
						if v, found := lp.paths[candKey]; found {
							if v != "" {
								hs := lp.pathHashes[candKey]
								if !lp.exact {
									hs = versionHashes(v)
								}
								t, ok = npmTarget{dir: path.Join(lockDir, d), version: v, hashes: hs}, true
							}
							return true
						}
					}
					if d == "." || d == "/" {
						break
					}
				}
			}
			return true
		}

		// Several pins (builds of a version too): unknown.
		if vs := ps[w.name]; len(vs) == 1 {
			t, ok = npmTarget{dir: lockDir, version: vs[0], hashes: versionHashes(vs[0])}, true
		}
		return true
	})
	return t, ok
}

// relUnder returns p relative to base when p is base or inside it.
func relUnder(base, p string) (string, bool) {
	base, p = path.Clean(base), path.Clean(p)
	if base == "." {
		if p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			return "", false
		}
		return p, true
	}
	if p == base {
		return ".", true
	}
	if rest, ok := strings.CutPrefix(p, base+"/"); ok {
		return rest, true
	}
	return "", false
}

// pinVersions returns the versions the lockfile nearest above the file
// from pins name at: an npm package's, or a Python distribution's when
// python. None without a lockfile, or for a name it doesn't pin.
func (l *libraryLookup) pinVersions(from, name string, python bool) []string {
	var vs []string
	l.nearestPins(from, python, []string{name}, func(_ string, ps pins) bool {
		for _, v := range ps[pinName(name, python)] {
			if !slices.Contains(vs, v) {
				vs = append(vs, v)
			}
		}
		return false
	})
	slices.Sort(vs)
	return vs
}

// nearestPins calls f with the pins of the lockfile nearest above the file
// from: an npm lockfile, or a Python one when python. For Python, a
// directory without a lockfile but with requirements files is the
// nearest when one of them names any of names (see requirementsFiles):
// f is called with each of those files' pins, until it returns true.
func (l *libraryLookup) nearestPins(from string, python bool, names []string, f func(string, pins) bool) {
	files := npmLockfiles
	if python {
		files = pyLockfiles
	}

	for d := path.Dir(from); ; d = path.Dir(d) {
		for _, lf := range files {
			if ps, ok := l.lockPins(path.Join(d, lf)); ok {
				f(path.Join(d, lf), ps)
				return
			}
		}
		if python {
			if reqs := l.requirementsFiles(d, names); len(reqs) > 0 {
				for _, r := range reqs {
					if ps, ok := l.lockPins(r); ok && f(r, ps) {
						break
					}
				}
				return
			}
		}
		if d == "." || d == "/" {
			return
		}
	}
}

// requirementsFiles returns the requirements files of the directory dir
// (requirements*.txt, requirements/*.txt) that may pin one of the
// distributions names: requirements.txt, and those naming one, found by
// search. A directory whose other files don't name them counts as having
// none.
func (l *libraryLookup) requirementsFiles(dir string, names []string) []string {
	var files []string
	if _, ok := l.lockPins(path.Join(dir, "requirements.txt")); ok {
		files = append(files, path.Join(dir, "requirements.txt"))
	}

	// The spellings a requirement may give a name, which pip matches
	// alike: -, _ and . are one, and case doesn't count.
	words := map[string]bool{}
	for _, name := range names {
		n := strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(name))
		for _, sep := range []string{"-", "_", "."} {
			words[strings.ReplaceAll(n, "-", sep)] = true
		}
	}
	for _, w := range slices.Sorted(maps.Keys(words)) {
		for _, p := range l.r.grepFold(w, []string{"*requirements*.txt"}) {
			if isRequirements(p) && (path.Dir(p) == dir || path.Dir(p) == path.Join(dir, "requirements")) && !slices.Contains(files, p) {
				files = append(files, p)
			}
		}
	}
	return files
}

// npmVersion returns v without build metadata.
func npmVersion(v string) string {
	v, _, _ = strings.Cut(v, "+")
	return v
}

// lockPins returns the pins of the lockfile p, cached; false if there is
// none.
func (l *libraryLookup) lockPins(p string) (pins, bool) {
	if ps, ok := l.locks[p]; ok {
		return ps, ps != nil
	}
	l.locks[p] = nil

	src, err := l.r.read(p)
	if err != nil {
		return nil, false
	}

	ps, hs := pins{}, hashes{}
	var lp lockPathPins
	switch base := path.Base(p); {
	case isRequirements(p):
		requirementsPins(src, ps, hs)
	case base == "package-lock.json", base == "npm-shrinkwrap.json":
		npmLockPins(src, ps, hs, &lp)
	case base == "pnpm-lock.yaml":
		pnpmLockPins(src, ps, hs, &lp)
	case base == "yarn.lock":
		yarnLockPins(src, ps, hs)
	case base == "bun.lock":
		bunLockPins(src, ps, hs, &lp)
	case base == "uv.lock", base == "poetry.lock", base == "pdm.lock":
		tomlLockPins(src, ps, hs)
	case base == "Pipfile.lock":
		pipfileLockPins(src, ps, hs)
	}

	for _, vs := range ps {
		slices.Sort(vs)
	}
	l.locks[p] = ps
	if l.lockHashes == nil {
		l.lockHashes = map[string]hashes{}
	}
	l.lockHashes[p] = hs
	if l.lockPaths == nil {
		l.lockPaths = map[string]lockPathPins{}
	}
	l.lockPaths[p] = lp
	return ps, true
}

// pinName normalizes a package name: an npm name as is, a Python
// distribution's as PEP 503 does (lower case, runs of -_. as one -).
func pinName(name string, python bool) string {
	if !python {
		return name
	}
	return strings.ToLower(pySeparators.ReplaceAllString(name, "-"))
}

var pySeparators = regexp.MustCompile(`[-_.]+`)

// npmLockPins reads package-lock.json / npm-shrinkwrap.json: "packages"
// keyed by install path (lockfile versions 2 and 3), or nested
// "dependencies" (version 1), with their integrity and install paths.
func npmLockPins(src []byte, ps pins, hs hashes, lp *lockPathPins) {
	lp.exact = true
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
			lp.set(cleanKey, "")
			continue
		}
		lp.set(cleanKey, p.Version)
		lp.setHash(cleanKey, p.Integrity)
		ps.add(pkgName, p.Version)
		hs.add(pkgName+"@"+p.Version, p.Integrity)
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
					lp.set(installPath, "")
				} else {
					lp.set(installPath, d.Version)
					lp.setHash(installPath, d.Integrity)
					ps.add(name, d.Version)
					hs.add(name+"@"+d.Version, d.Integrity)
				}
				deps(d.Dependencies, installPath, depth+1)
			}
		}
	}
	deps(lock.Dependencies, "", 0)
}

// pnpmLockPins reads pnpm-lock.yaml's packages, snapshots and importers:
// keys /name@version (version 6), name@version (9) or /name/version (5),
// with any peer suffix after ( or _; a package's resolution line has its
// integrity, importers (or v5/v6 root dependencies) map each importer's
// direct node_modules path to its pinned version, and snapshots (v9) or
// packages (v5/v6) record each package's direct dependency edges.
func pnpmLockPins(src []byte, ps pins, hs hashes, lp *lockPathPins) {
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
				lp.hasImporters = true
			}
			if isPnpmDepGroup(section) {
				lp.hasImporters = true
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
						hs.add(key, val)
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
				ps.add(name, version)
				key = name + "@" + version
				curPkgKey = name + "@" + npmVersion(version)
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
					lp.set(path.Join(importer, "node_modules", depPkg), cleanPnpmImporterVersion(v))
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
					lp.set(path.Join(importer, "node_modules", depPkg), cleanPnpmImporterVersion(v))
				}
			}
		}
	}
	flushPkg()
	if len(snapDeps) > 0 {
		lp.pkgDeps = snapDeps
	} else if len(pkgDeps) > 0 {
		lp.pkgDeps = pkgDeps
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

// pnpmIntegrity is a pnpm-lock.yaml resolution's integrity.
var pnpmIntegrity = regexp.MustCompile(`\bintegrity:\s*(?:"([^"]+)"|'([^']+)'|([^,}\s]+))`)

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

// yarnLockPins reads yarn.lock: entries headed by the specs they resolve
// ("zod@^3.22.0", "zod@npm:^3.22.0":), each with a version line (version
// "3.22.4", or version: 3.22.4 from yarn 2 on), and its hash: yarn 1's
// integrity line, or from yarn 2 on a checksum line, of yarn's own zip of
// the package, kept as yarn:<checksum>. Aliased specs (alias@npm:real@^1)
// are not recorded as pins for the alias name.
func yarnLockPins(src []byte, ps pins, hs hashes) {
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
				ps.add(n, version)
				for _, h := range entryHashes {
					hs.add(n+"@"+version, h)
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

// yarnHeaderNames returns the package names of a yarn.lock entry's header
// (including both alias and target names, for doc-stripping).
func yarnHeaderNames(header string) []string {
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

// bunLockPins reads bun.lock (JSON with trailing commas): "packages",
// each an array whose first element is name@version and whose last, for
// a registry package, its integrity, and maps each key to its install
// path.
func bunLockPins(src []byte, ps pins, hs hashes, lp *lockPathPins) {
	lp.exact = true
	var lock struct {
		Workspaces map[string]struct {
			Name string
		}
		Packages map[string][]json.RawMessage
	}
	if json.Unmarshal(stripJSONC(src), &lock) != nil {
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
			ps.add(name, version)
			var integrity string
			if len(p) > 1 && json.Unmarshal(p[len(p)-1], &integrity) == nil && strings.HasPrefix(integrity, "sha") {
				hs.add(id, integrity)
			} else {
				integrity = ""
			}
			if installPath != "" {
				if lastSeg != name || strings.Contains(version, ":") {
					lp.set(installPath, "")
				} else {
					lp.set(installPath, version)
					lp.setHash(installPath, integrity)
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

// tomlLockPins reads uv.lock, poetry.lock and pdm.lock: [[package]]
// tables, each with a name, a version and its files' hashes (uv's sdist
// and wheels, poetry's and pdm's files).
func tomlLockPins(src []byte, ps pins, hs hashes) {
	in := false
	name, version := "", ""
	var fileHashes []string
	flush := func() {
		if name != "" {
			ps.add(pinName(name, true), version)
			for _, h := range fileHashes {
				hs.add(pinName(name, true)+"=="+version, h)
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

// tomlHash is a file's hash in a TOML lockfile.
var tomlHash = regexp.MustCompile(`\bhash\s*=\s*"(sha256:[0-9a-f]{64})"`)

// pipfileLockPins reads Pipfile.lock: "default" and "develop", each
// version ==-pinned.
func pipfileLockPins(src []byte, ps pins, hs hashes) {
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
				ps.add(pinName(name, true), v)
				for _, h := range p.Hashes {
					hs.add(pinName(name, true)+"=="+v, h)
				}
			}
		}
	}
}

// requirement is a requirements line pinned with == or ===: name, any
// extras, the version, and an optional environment marker.
var (
	requirement        = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*===?\s*([A-Za-z0-9.+!_-]+)\s*(?:;.*)?$`)
	requirementComment = regexp.MustCompile(`(?:^|\s+)#.*$`)
	requirementOption  = regexp.MustCompile(`\s+(?:--|-C(?:\s|=|$))`)
)

// requirementsPins reads a requirements.txt's == pins, and their
// --hash options (pip-compile --generate-hashes), on continued lines too.
func requirementsPins(src []byte, ps pins, hs hashes) {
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
			ps.add(pinName(m[1], true), m[2])
			for _, h := range requirementHashes(line) {
				hs.add(pinName(m[1], true)+"=="+m[2], h)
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
		if pyHash.MatchString(val) {
			out = append(out, val)
		}
	}
	return out
}

// dependencyWord is a word of a dependency file's line that may name a
// package: zod, @scope/name, node_modules/zod, zod@^3.22.0, confluent-kafka.
var dependencyWord = regexp.MustCompile(`@?[A-Za-z0-9][A-Za-z0-9@/._~-]*`)

// pkgChanged reports whether the change may add or re-pin the package
// name (as changedPackages normalizes it).
func (l *libraryLookup) pkgChanged(name string) bool {
	return l.allChanged || l.changedPkgs[name]
}

// changedPackages returns the names of the packages the change adds,
// re-pins or replaces, normalized for both ecosystems (see pinName):
// every word on a line the diff adds to a lockfile or manifest, and the
// names of the entries the line is in (a lockfile's version or hash line
// names no package); every word on a line it deletes from one (a deleted
// lockfile's packages fall back to another's pins); and every word of one
// it moves or copies (the pins now govern other files). It errs towards
// more: a package wrongly in it only loses its doc comments. known is
// false when a dependency file the diff changes can't be read on its new
// side, or doesn't hold the lines the diff adds: any package may be
// re-pinned then.
func (l *libraryLookup) changedPackages(diff string) (changed map[string]bool, known bool) {
	out := map[string]bool{}
	known = true
	mark := func(s string) {
		s = strings.Trim(s, "\"'/")
		if i := strings.LastIndex("/"+s, "/node_modules/"); i >= 0 {
			s = s[i+len("node_modules/"):]
		}
		if i := strings.LastIndex(s, "@"); i > 0 {
			s = s[:i]
		}
		// pnpm 5's /name/version too.
		for _, n := range []string{s, path.Dir(s)} {
			if n != "" && n != "." {
				out[n] = true
				out[pinName(n, true)] = true
			}
		}
	}
	markWords := func(line string) {
		for _, w := range dependencyWord.FindAllString(line, -1) {
			mark(w)
		}
	}

	for p, lines := range addedLines(diff) {
		if !isDependencyFile(p) || isCargoDependencyFile(p) {
			continue
		}

		src, err := l.r.read(p)
		if err != nil {
			known = false
			continue
		}
		all := strings.Split(string(src), "\n")
		entries := entryChains(p, all)
		for n := range lines {
			if n < 1 || n > len(all) {
				known = false
				continue
			}
			markWords(all[n-1])
			for e := entries[n-1]; e != nil; e = e.parent {
				for _, w := range e.names {
					mark(w)
				}
			}
		}
	}

	for p, lines := range deletedLines(diff) {
		if !isDependencyFile(p) || isCargoDependencyFile(p) {
			continue
		}

		for _, line := range lines {
			markWords(line)
		}
	}

	for _, sec := range cargoDiffSections(diff) {
		if sec.isCopy || sec.isRename {
			continue
		}

		var oldSrc, newSrc []byte
		var ok bool
		filePath := sec.newPath
		if filePath == "" {
			filePath = sec.oldPath
		}

		switch {
		case sec.isDeleted:
			if len(sec.hunks) != 1 || sec.hunks[0].oldStart != 1 || sec.hunks[0].newStart != 0 || sec.hunks[0].newCount != 0 {
				known = false
				continue
			}
			oldSrc, ok = reverseApplyHunks(nil, sec.hunks)
		case sec.isNew:
			src, err := l.r.read(sec.newPath)
			if err != nil {
				known = false
				continue
			}
			newSrc = src
			ok = true
		default:
			src, err := l.r.read(sec.newPath)
			if err != nil {
				known = false
				continue
			}
			newSrc = src
			oldSrc, ok = reverseApplyHunks(newSrc, sec.hunks)
		}
		if !ok {
			known = false
			continue
		}

		var names []string
		if path.Base(filePath) == "Cargo.lock" {
			names, ok = cargoLockChanged(oldSrc, newSrc)
		} else {
			names, ok = cargoTomlChanged(oldSrc, newSrc)
		}
		if !ok {
			known = false
			continue
		}
		for _, name := range names {
			mark(name)
		}
	}

	for _, mv := range movedFiles(diff) {
		// A copy leaves its source in place.
		if !isDependencyFile(mv.to) && (mv.copy || !isDependencyFile(mv.from)) {
			continue
		}
		src, err := l.r.repo.NewSideFile(l.r.ctx, mv.to)
		if err != nil {
			known = false
			continue
		}
		for line := range strings.SplitSeq(string(src), "\n") {
			markWords(line)
		}
	}

	return out, known
}

// deletedLines returns, per file on the diff's old side, the text of the
// lines it deletes; not a copy's, whose source stays as it was.
func deletedLines(diff string) map[string][]string {
	out := map[string][]string{}
	var file string
	inHunk, copied := false, false
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, inHunk, copied = "", false, false
		case !inHunk && strings.HasPrefix(l, "copy from "):
			copied = true
		case copied:
		case !inHunk && strings.HasPrefix(l, "--- "):
			// As the new side's header, a/ for b/.
			file = strings.TrimPrefix(NewFilePath("+++ "+strings.TrimPrefix(l, "--- ")), "a/")
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
		case inHunk && file != "" && strings.HasPrefix(l, "-"):
			out[file] = append(out[file], l[1:])
		}
	}
	return out
}

// deletedFiles returns the files the diff deletes.
func deletedFiles(diff string) []string {
	var out []string
	deleted := false
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			deleted = false
		case strings.HasPrefix(l, "deleted file mode "):
			deleted = true
		case deleted && strings.HasPrefix(l, "--- "):
			if p := strings.TrimPrefix(NewFilePath("+++ "+strings.TrimPrefix(l, "--- ")), "a/"); p != "" {
				out = append(out, p)
			}
			deleted = false
		}
	}
	return out
}

// move is a file the diff renames or copies.
type move struct {
	from, to string
	copy     bool
}

// movedFiles returns the files the diff renames or copies, from git's
// extended headers ("rename from <path>", "copy to <path>"), whose paths
// git may quote.
func movedFiles(diff string) []move {
	var out []move
	var from string
	inHunk, copied := false, false
	unquote := func(p string) string {
		if strings.HasPrefix(p, "\"") {
			u, err := strconv.Unquote(p)
			if err != nil {
				return ""
			}
			return u
		}
		return p
	}
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			from, inHunk = "", false
		case inHunk:
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
		case strings.HasPrefix(l, "rename from "):
			from, copied = unquote(strings.TrimPrefix(l, "rename from ")), false
		case strings.HasPrefix(l, "copy from "):
			from, copied = unquote(strings.TrimPrefix(l, "copy from ")), true
		case strings.HasPrefix(l, "rename to "), strings.HasPrefix(l, "copy to "):
			_, to, _ := strings.Cut(l, " to ")
			if to = unquote(to); from != "" && to != "" {
				out = append(out, move{from, to, copied})
			}
		}
	}
	return out
}

// entry is a lockfile entry a line is in: the package names its key
// gives, and the entry it is in.
type entry struct {
	names  []string
	parent *entry
}

// entryChains returns, for each of lines (of the dependency file p), the
// innermost lockfile entry it is in, nil for none, in one pass: a TOML
// lockfile's [[package]] by its name; a requirements file's requirement a
// continued line is part of; a JSON file's enclosing keys, by its
// brackets (a Pipfile.lock hash is in "hashes", in its package's key);
// else the lines a line is nested in by indentation, each above and
// indented less than the one before. Cargo.toml and Cargo.lock are
// handled by decode-and-compare in changedPackages.
func entryChains(p string, lines []string) []*entry {
	switch base := path.Base(p); {
	case isRequirements(p):
		return requirementChains(lines)
	case base == "uv.lock" || base == "poetry.lock" || base == "pdm.lock":
		return pyLockChains(lines)
	case jsonDependencyFiles[base]:
		return jsonChains(lines)
	default:
		return indentChains(lines, base == "yarn.lock")
	}
}

func isCargoDependencyFile(p string) bool {
	base := path.Base(p)
	return base == "Cargo.toml" || base == "Cargo.lock"
}

type cargoDiffSection struct {
	oldPath   string
	newPath   string
	isNew     bool
	isDeleted bool
	isCopy    bool
	isRename  bool
	hunks     []diffHunk
}

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []hunkLine
}

type hunkLine struct {
	op   byte
	text string
}

func parseHunkHeader(line string) (diffHunk, bool) {
	rest, ok := strings.CutPrefix(line, "@@ -")
	if !ok {
		return diffHunk{}, false
	}
	oldPart, rest, ok := strings.Cut(rest, " +")
	if !ok {
		return diffHunk{}, false
	}
	newPart, _, ok := strings.Cut(rest, " @@")
	if !ok {
		return diffHunk{}, false
	}

	parseRange := func(s string) (start, count int, ok bool) {
		a, b, hasComma := strings.Cut(s, ",")
		start, err := strconv.Atoi(a)
		if err != nil || start < 0 {
			return 0, 0, false
		}
		if !hasComma {
			return start, 1, true
		}
		count, err = strconv.Atoi(b)
		if err != nil || count < 0 {
			return 0, 0, false
		}
		return start, count, true
	}

	os, oc, ok := parseRange(oldPart)
	if !ok {
		return diffHunk{}, false
	}
	ns, nc, ok := parseRange(newPart)
	if !ok {
		return diffHunk{}, false
	}
	return diffHunk{
		oldStart: os,
		oldCount: oc,
		newStart: ns,
		newCount: nc,
	}, true
}

func cargoDiffSections(diff string) []cargoDiffSection {
	var sections []cargoDiffSection
	var cur *cargoDiffSection
	var curHunk *diffHunk
	inHunk := false

	flushHunk := func() {
		if cur != nil && curHunk != nil {
			cur.hunks = append(cur.hunks, *curHunk)
			curHunk = nil
		}
	}
	flushSection := func() {
		flushHunk()
		if cur != nil && (isCargoDependencyFile(cur.newPath) || isCargoDependencyFile(cur.oldPath)) {
			sections = append(sections, *cur)
		}
		cur = nil
		inHunk = false
	}

	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			flushSection()
			cur = &cargoDiffSection{}
			continue
		}
		if cur == nil {
			continue
		}
		if !inHunk {
			switch {
			case strings.HasPrefix(l, "new file mode "):
				cur.isNew = true
			case strings.HasPrefix(l, "deleted file mode "):
				cur.isDeleted = true
			case strings.HasPrefix(l, "copy from "):
				cur.isCopy = true
			case strings.HasPrefix(l, "rename from "):
				cur.isRename = true
			case strings.HasPrefix(l, "--- "):
				raw := strings.TrimPrefix(l, "--- ")
				if raw == "/dev/null" {
					cur.isNew = true
				} else {
					cur.oldPath = strings.TrimPrefix(NewFilePath("+++ "+raw), "a/")
				}
			case strings.HasPrefix(l, "+++ "):
				raw := strings.TrimPrefix(l, "+++ ")
				if raw == "/dev/null" {
					cur.isDeleted = true
				} else {
					cur.newPath = NewFilePath(l)
				}
			case strings.HasPrefix(l, "@@ "):
				inHunk = true
				if h, ok := parseHunkHeader(l); ok {
					curHunk = &h
				} else {
					curHunk = &diffHunk{oldCount: -1, newCount: -1}
				}
			}
			continue
		}
		if strings.HasPrefix(l, "@@ ") {
			flushHunk()
			if h, ok := parseHunkHeader(l); ok {
				curHunk = &h
			} else {
				curHunk = &diffHunk{oldCount: -1, newCount: -1}
			}
			continue
		}
		if curHunk == nil || l == "" || strings.HasPrefix(l, `\`) {
			continue
		}
		if op := l[0]; op == ' ' || op == '+' || op == '-' {
			curHunk.lines = append(curHunk.lines, hunkLine{op: op, text: l[1:]})
		}
	}
	flushSection()
	return sections
}

func reverseApplyHunks(newSrc []byte, hunks []diffHunk) ([]byte, bool) {
	text := string(newSrc)
	trailingNL := strings.HasSuffix(text, "\n")
	if trailingNL {
		text = strings.TrimSuffix(text, "\n")
	}
	var newLines []string
	if text != "" {
		newLines = strings.Split(text, "\n")
	}

	var oldLines []string
	cursor := 0
	for _, h := range hunks {
		if h.oldCount < 0 || h.newCount < 0 {
			return nil, false
		}
		target := h.newStart - 1
		if h.newCount == 0 {
			target = h.newStart
		}
		if target < cursor || target > len(newLines) {
			return nil, false
		}
		oldLines = append(oldLines, newLines[cursor:target]...)
		newIdx := target
		seenOld := 0
		seenNew := 0
		for _, hl := range h.lines {
			switch hl.op {
			case ' ':
				if newIdx >= len(newLines) || newLines[newIdx] != hl.text {
					return nil, false
				}
				oldLines = append(oldLines, hl.text)
				newIdx++
				seenOld++
				seenNew++
			case '+':
				if newIdx >= len(newLines) || newLines[newIdx] != hl.text {
					return nil, false
				}
				newIdx++
				seenNew++
			case '-':
				oldLines = append(oldLines, hl.text)
				seenOld++
			default:
				return nil, false
			}
		}
		if seenOld != h.oldCount || seenNew != h.newCount {
			return nil, false
		}
		cursor = newIdx
	}
	oldLines = append(oldLines, newLines[cursor:]...)

	out := strings.Join(oldLines, "\n")
	if trailingNL && out != "" {
		out += "\n"
	}
	return []byte(out), true
}

type cargoLockOwner struct {
	name    string
	version string
	source  string
}

func cargoLockChanged(oldSrc, newSrc []byte) ([]string, bool) {
	oldPkgs, oldEdges, oldMeta, ok := cargoLockPackageSets(oldSrc)
	if !ok {
		return nil, false
	}
	newPkgs, newEdges, newMeta, ok := cargoLockPackageSets(newSrc)
	if !ok {
		return nil, false
	}
	if oldMeta != newMeta {
		return nil, false
	}

	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	markEdgeDiff := func(owner cargoLockOwner) {
		od := oldEdges[owner]
		nd := newEdges[owner]
		for edge := range od {
			if !nd[edge] {
				depName, _, _ := parseCargoLockDep(edge)
				add(depName)
			}
		}
		for edge := range nd {
			if !od[edge] {
				depName, _, _ := parseCargoLockDep(edge)
				add(depName)
			}
		}
	}

	for name, newSet := range newPkgs {
		if !maps.Equal(oldPkgs[name], newSet) {
			add(name)
		}
	}
	for name := range oldPkgs {
		if _, exists := newPkgs[name]; !exists {
			add(name)
		}
	}
	for owner := range newEdges {
		if !maps.Equal(oldEdges[owner], newEdges[owner]) {
			markEdgeDiff(owner)
		}
	}
	for owner := range oldEdges {
		if _, exists := newEdges[owner]; !exists {
			markEdgeDiff(owner)
		}
	}
	return out, true
}

func cargoLockPackageSets(src []byte) (pkgs map[string]map[string]bool, edges map[cargoLockOwner]map[string]bool, meta string, ok bool) {
	pkgs = map[string]map[string]bool{}
	edges = map[cargoLockOwner]map[string]bool{}
	if len(strings.TrimSpace(string(src))) == 0 {
		return pkgs, edges, "", true
	}

	var doc map[string]any
	if err := toml.Unmarshal(src, &doc); err != nil {
		return nil, nil, "", false
	}
	if rawMeta, exists := doc["metadata"]; exists {
		b, err := json.Marshal(rawMeta)
		if err != nil {
			return nil, nil, "", false
		}
		meta = string(b)
	}
	rawPkgs, exists := doc["package"]
	if !exists {
		return pkgs, edges, meta, true
	}
	pkgSlice, ok := rawPkgs.([]any)
	if !ok {
		return nil, nil, "", false
	}

	for _, item := range pkgSlice {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, nil, "", false
		}
		name, ok := m["name"].(string)
		if !ok || name == "" {
			return nil, nil, "", false
		}
		sig, ver, pkgSrc, deps, ok := cargoLockEntrySig(m)
		if !ok {
			return nil, nil, "", false
		}
		if pkgs[name] == nil {
			pkgs[name] = map[string]bool{}
		}
		pkgs[name][sig] = true
		if len(deps) > 0 {
			owner := cargoLockOwner{
				name:    name,
				version: ver,
				source:  pkgSrc,
			}
			if edges[owner] == nil {
				edges[owner] = map[string]bool{}
			}
			for _, d := range deps {
				edges[owner][d] = true
			}
		}
	}
	return pkgs, edges, meta, true
}

func cargoLockEntrySig(m map[string]any) (sig, ver, src string, deps []string, ok bool) {
	strField := func(k string) (string, bool) {
		v, ok := m[k]
		if !ok {
			return "", true
		}
		s, ok := v.(string)
		return s, ok
	}
	ver, ok = strField("version")
	if !ok {
		return "", "", "", nil, false
	}
	src, ok = strField("source")
	if !ok {
		return "", "", "", nil, false
	}
	sum, ok := strField("checksum")
	if !ok {
		return "", "", "", nil, false
	}

	if rawDeps, exists := m["dependencies"]; exists {
		ds, ok := rawDeps.([]any)
		if !ok {
			return "", "", "", nil, false
		}
		deps = make([]string, 0, len(ds))
		for _, d := range ds {
			s, ok := d.(string)
			if !ok {
				return "", "", "", nil, false
			}
			deps = append(deps, s)
		}
		slices.Sort(deps)
	}

	b, err := json.Marshal(struct {
		Version      string   `json:"version"`
		Source       string   `json:"source"`
		Checksum     string   `json:"checksum"`
		Dependencies []string `json:"dependencies"`
	}{
		Version:      ver,
		Source:       src,
		Checksum:     sum,
		Dependencies: deps,
	})
	if err != nil {
		return "", "", "", nil, false
	}
	return string(b), ver, src, deps, true
}

type cargoDepEntry struct {
	key  string
	pkg  string
	json string
}

func cargoTomlChanged(oldSrc, newSrc []byte) ([]string, bool) {
	oldEntries, oldReplace, ok := cargoTomlDepEntries(oldSrc)
	if !ok {
		return nil, false
	}
	newEntries, newReplace, ok := cargoTomlDepEntries(newSrc)
	if !ok {
		return nil, false
	}
	if oldReplace != newReplace {
		return nil, false
	}

	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}

	for id, ne := range newEntries {
		oe, exists := oldEntries[id]
		if !exists || oe.json != ne.json {
			add(ne.key)
			add(ne.pkg)
			if exists {
				add(oe.pkg)
			}
		}
	}
	for id, oe := range oldEntries {
		if _, exists := newEntries[id]; !exists {
			add(oe.key)
			add(oe.pkg)
		}
	}
	return out, true
}

func cargoTomlDepEntries(src []byte) (entries map[string]cargoDepEntry, replace string, ok bool) {
	entries = map[string]cargoDepEntry{}
	if len(strings.TrimSpace(string(src))) == 0 {
		return entries, "", true
	}

	var doc map[string]any
	if err := toml.Unmarshal(src, &doc); err != nil {
		return nil, "", false
	}

	addTable := func(prefix string, raw any) {
		tbl, ok := raw.(map[string]any)
		if !ok {
			return
		}
		for k, v := range tbl {
			b, err := json.Marshal(v)
			if err != nil {
				continue
			}
			pkg := ""
			if vm, ok := v.(map[string]any); ok {
				if p, ok := vm["package"].(string); ok {
					pkg = p
				}
			}
			id := prefix + "\x00" + k
			entries[id] = cargoDepEntry{
				key:  k,
				pkg:  pkg,
				json: string(b),
			}
		}
	}

	hasMixedAliases := func(tbl map[string]any) bool {
		_, hasDevHyphen := tbl["dev-dependencies"]
		_, hasDevUnder := tbl["dev_dependencies"]
		if hasDevHyphen && hasDevUnder {
			return true
		}
		_, hasBuildHyphen := tbl["build-dependencies"]
		_, hasBuildUnder := tbl["build_dependencies"]
		return hasBuildHyphen && hasBuildUnder
	}
	if hasMixedAliases(doc) {
		return nil, "", false
	}

	depTables := []struct {
		raw   string
		canon string
	}{
		{raw: "dependencies", canon: "dependencies"},
		{raw: "dev-dependencies", canon: "dev-dependencies"},
		{raw: "dev_dependencies", canon: "dev-dependencies"},
		{raw: "build-dependencies", canon: "build-dependencies"},
		{raw: "build_dependencies", canon: "build-dependencies"},
	}
	for _, dt := range depTables {
		if raw, ok := doc[dt.raw]; ok {
			addTable(dt.canon, raw)
		}
	}
	if ws, ok := doc["workspace"].(map[string]any); ok {
		if raw, ok := ws["dependencies"]; ok {
			addTable("workspace.dependencies", raw)
		}
	}
	if target, ok := doc["target"].(map[string]any); ok {
		for tgtName, rawTgt := range target {
			tgtTbl, ok := rawTgt.(map[string]any)
			if !ok {
				continue
			}
			if hasMixedAliases(tgtTbl) {
				return nil, "", false
			}
			for _, dt := range depTables {
				if raw, ok := tgtTbl[dt.raw]; ok {
					addTable("target."+tgtName+"."+dt.canon, raw)
				}
			}
		}
	}
	if patch, ok := doc["patch"].(map[string]any); ok {
		for regName, rawReg := range patch {
			addTable("patch."+regName, rawReg)
		}
	}
	if raw, ok := doc["replace"]; ok {
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, "", false
		}
		replace = string(b)
	}
	return entries, replace, true
}

// jsonDependencyFiles are the dependency files that are JSON (bun.lock's
// with trailing commas).
var jsonDependencyFiles = set("package.json", "package-lock.json", "npm-shrinkwrap.json", "bun.lock", "Pipfile.lock")

// requirementChains gives each line of a requirement continued with \ the
// requirement's first line.
func requirementChains(lines []string) []*entry {
	out := make([]*entry, len(lines))
	var cur *entry
	for i, line := range lines {
		if i > 0 && strings.HasSuffix(strings.TrimRight(lines[i-1], " \t\r"), "\\") && cur != nil {
			out[i] = cur
			continue
		}
		cur = &entry{names: dependencyWord.FindAllString(line, -1)}
	}
	return out
}

// pyLockChains gives each line from a [[package]] table to the next the
// table's name.
func pyLockChains(lines []string) []*entry {
	out := make([]*entry, len(lines))
	var cur *entry
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "[[package]]" {
			cur = &entry{}
			continue
		}
		if cur == nil {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && cur.names == nil && strings.TrimSpace(k) == "name" {
			cur.names = []string{strings.Trim(strings.TrimSpace(v), "\"'")}
		}
		out[i] = cur
	}
	return out
}

// jsonChains gives each line the objects and arrays open at its start,
// named by their keys, and the key whose value it continues, whatever the
// layout. Keys are decoded as JSON strings; comments (bun.lock's JSONC)
// are skipped.
func jsonChains(lines []string) []*entry {
	out := make([]*entry, len(lines))
	var stack []*entry
	var str strings.Builder
	inString, escaped, inBlock := false, false, false
	last, key := "", ""
	top := func() *entry {
		if len(stack) == 0 {
			return nil
		}
		return stack[len(stack)-1]
	}
	named := func(key string, parent *entry) *entry {
		return &entry{names: dependencyWord.FindAllString(key, -1), parent: parent}
	}
	for i, line := range lines {
		out[i] = top()
		if key != "" {
			// A value on the lines after its key.
			out[i] = named(key, out[i])
		}
		for j := 0; j < len(line); j++ {
			c := line[j]
			switch {
			case inBlock:
				if c == '*' && j+1 < len(line) && line[j+1] == '/' {
					inBlock = false
					j++
				}
			case inString && escaped:
				escaped = false
				str.WriteByte(c)
			case inString && c == '\\':
				escaped = true
				str.WriteByte(c)
			case inString && c == '"':
				inString, last = false, jsonString(str.String())
			case inString:
				str.WriteByte(c)
			case c == '/' && j+1 < len(line) && line[j+1] == '/':
				j = len(line)
			case c == '/' && j+1 < len(line) && line[j+1] == '*':
				inBlock = true
				j++
			case c == '"':
				inString = true
				str.Reset()
			case c == ':':
				key, last = last, ""
				// The key's own line, wherever the key was, with what
				// the line already continues.
				out[i] = named(key, out[i])
			case c == '{' || c == '[':
				stack = append(stack, named(key, top()))
				key, last = "", ""
			case c == '}' || c == ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				key, last = "", ""
			case c == ',':
				key, last = "", ""
			}
		}
	}
	return out
}

// jsonString decodes the body of a JSON string, escapes included; one
// that doesn't decode is kept as written (its file doesn't parse, so
// pins nothing).
func jsonString(raw string) string {
	var s string
	if json.Unmarshal([]byte(`"`+raw+`"`), &s) != nil {
		return raw
	}
	return s
}

// indentChains gives each line the nearest line above indented less, and
// so on outwards: the keys of YAML and yarn.lock entries (yarn's headers
// read by yarnHeaderNames).
func indentChains(lines []string, yarn bool) []*entry {
	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }
	out := make([]*entry, len(lines))
	type open struct {
		indent int
		e      *entry
	}
	var stack []open
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		in := indent(line)
		for len(stack) > 0 && stack[len(stack)-1].indent >= in {
			stack = stack[:len(stack)-1]
		}
		var parent *entry
		if len(stack) > 0 {
			parent = stack[len(stack)-1].e
		}
		out[i] = parent

		key := strings.TrimSpace(line)
		key = strings.TrimSuffix(strings.TrimSuffix(key, "{"), " ")
		key = strings.TrimSuffix(key, ":")
		names := dependencyWord.FindAllString(key, -1)
		if yarn {
			names = yarnHeaderNames(key)
		}
		stack = append(stack, open{in, &entry{names: names, parent: parent}})
	}
	return out
}

// Cargo.toml dependency resolution: which crates.io crates a Rust file's
// nearest package declares, with hyphen-to-underscore normalization,
// package renames, workspace inheritance, and exclusion of path, git,
// alternate-registry, workspace-member and standard crates.

// cargoManifest holds the subset of Cargo.toml read for dependency
// resolution.
type cargoManifest struct {
	Package           *cargoPackage              `toml:"package"`
	Lib               *cargoLib                  `toml:"lib"`
	Workspace         *cargoWorkspace            `toml:"workspace"`
	Dependencies      map[string]any             `toml:"dependencies"`
	DevDependencies   map[string]any             `toml:"dev-dependencies"`
	BuildDependencies map[string]any             `toml:"build-dependencies"`
	Target            map[string]cargoTargetDeps `toml:"target"`
	Patch             map[string]map[string]any  `toml:"patch"`
	Replace           map[string]any             `toml:"replace"`
	invalid           bool
}

// cargoPackage holds a package's name, edition, build script, and
// optional explicit workspace path.
type cargoPackage struct {
	Name      string `toml:"name"`
	Edition   any    `toml:"edition"`
	Build     any    `toml:"build"`
	Workspace string `toml:"workspace"`
}

// cargoLib holds a package's custom [lib] name, if declared.
type cargoLib struct {
	Name string `toml:"name"`
}

// cargoWorkspace holds workspace members, excludes, shared package
// fields, and shared dependencies.
type cargoWorkspace struct {
	Members      []string               `toml:"members"`
	Exclude      []string               `toml:"exclude"`
	Package      *cargoWorkspacePackage `toml:"package"`
	Dependencies map[string]any         `toml:"dependencies"`
}

// cargoWorkspacePackage holds the inherited [workspace.package] fields
// Bark reads.
type cargoWorkspacePackage struct {
	Edition string `toml:"edition"`
}

// cargoTargetDeps holds the dependency tables under [target.<cfg>].
type cargoTargetDeps struct {
	Dependencies      map[string]any `toml:"dependencies"`
	DevDependencies   map[string]any `toml:"dev-dependencies"`
	BuildDependencies map[string]any `toml:"build-dependencies"`
}

// cargoDep is a parsed Cargo.toml dependency entry.
type cargoDep struct {
	pkg         string
	hasVersion  bool
	workspace   bool
	nonCratesIO bool
	ok          bool
}

// rustStdCrates are Rust's standard library crates, left out like Go's
// standard library.
var rustStdCrates = set("std", "core", "alloc", "proc_macro", "test")

// rustCrateIdent returns the identifier Rust code uses for a Cargo crate
// name: hyphens become underscores.
func rustCrateIdent(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}

// cargoManifest reads and caches dir's Cargo.toml, or returns nil if
// there is none.
func (r *related) cargoManifest(dir string) *cargoManifest {
	if r.cargoManifests == nil {
		r.cargoManifests = map[string]*cargoManifest{}
	}
	if m, ok := r.cargoManifests[dir]; ok {
		return m
	}

	var m *cargoManifest
	if src, err := r.read(path.Join(dir, "Cargo.toml")); err == nil {
		m = &cargoManifest{}
		if err := toml.Unmarshal(src, m); err != nil {
			m = &cargoManifest{invalid: true}
		}
	}

	r.cargoManifests[dir] = m
	return m
}

// nearestCargoPackage walks up from from's directory to the repository
// root and returns the nearest Cargo.toml with a [package]. An invalid
// Cargo.toml, or a virtual workspace root without [package], stops the
// walk.
func (r *related) nearestCargoPackage(from string) (string, *cargoManifest) {
	for d := path.Dir(from); ; d = path.Dir(d) {
		m := r.cargoManifest(d)
		switch {
		case m == nil:
		case m.invalid:
			return "", nil
		case m.Package != nil:
			return d, m
		case m.Workspace != nil:
			return "", nil
		}

		if d == "." || d == "/" {
			return "", nil
		}
	}
}

// cargoWorkspaceRoot returns the workspace root governing pkg at pkgDir,
// if any.
func (r *related) cargoWorkspaceRoot(pkgDir string, pkg *cargoManifest) (string, *cargoManifest, bool) {
	if pkg.Workspace != nil {
		return pkgDir, pkg, true
	}

	if pkg.Package != nil && pkg.Package.Workspace != "" {
		wsDir := path.Clean(path.Join(pkgDir, pkg.Package.Workspace))
		if strings.HasPrefix(wsDir, "..") || strings.HasPrefix(wsDir, "/") {
			return "", nil, false
		}
		ws := r.cargoManifest(wsDir)
		if ws == nil || ws.invalid || ws.Workspace == nil {
			return "", nil, false
		}
		return wsDir, ws, true
	}

	for d := path.Dir(pkgDir); ; d = path.Dir(d) {
		if d == pkgDir {
			break
		}
		cm := r.cargoManifest(d)
		switch {
		case cm == nil:
		case cm.invalid:
			return "", nil, false
		case cm.Workspace != nil:
			if rel, ok := relUnder(d, pkgDir); ok && cargoExcluded(rel, cm.Workspace.Exclude) {
				return "", nil, false
			}
			return d, cm, true
		}

		if d == "." || d == "/" {
			break
		}
	}

	return "", nil, false
}

// cargoWorkspaceMembers returns the normalized Rust crate identifiers of
// every package belonging to the workspace at wsDir.
func (r *related) cargoWorkspaceMembers(wsDir string, ws *cargoManifest) map[string]bool {
	if r.cargoMembers == nil {
		r.cargoMembers = map[string]map[string]bool{}
	}
	if cached, ok := r.cargoMembers[wsDir]; ok {
		return cached
	}

	members := map[string]bool{}
	addNames := func(m *cargoManifest) {
		if m == nil || m.invalid {
			return
		}
		if m.Package != nil && m.Package.Name != "" {
			members[rustCrateIdent(m.Package.Name)] = true
		}
		if m.Lib != nil && m.Lib.Name != "" {
			members[rustCrateIdent(m.Lib.Name)] = true
		}
	}

	if ws.Package != nil {
		addNames(ws)
	}

	var candidates []string
	if found, err := r.repo.Grep(r.ctx, "package", "*Cargo.toml"); err == nil {
		candidates = append(candidates, found...)
	}
	for _, pat := range ws.Workspace.Members {
		if !strings.ContainsAny(pat, "*?[") {
			candidates = append(candidates, path.Clean(path.Join(wsDir, pat, "Cargo.toml")))
		}
	}
	for p := range r.diffFiles {
		if path.Base(p) == "Cargo.toml" {
			candidates = append(candidates, p)
		}
	}

	slices.Sort(candidates)
	for _, p := range slices.Compact(candidates) {
		if path.Base(p) != "Cargo.toml" {
			continue
		}
		dir := path.Dir(p)
		rel, ok := relUnder(wsDir, dir)
		if !ok || rel == "." {
			continue
		}
		if !cargoMatchesAny(rel, ws.Workspace.Members) || cargoExcluded(rel, ws.Workspace.Exclude) {
			continue
		}
		addNames(r.cargoManifest(dir))
	}

	r.cargoMembers[wsDir] = members
	return members
}

// cargoMatchesAny reports whether rel matches any Cargo workspace glob in
// patterns.
func cargoMatchesAny(rel string, patterns []string) bool {
	for _, pat := range patterns {
		if cargoGlobMatch(pat, rel) {
			return true
		}
	}
	return false
}

// cargoExcluded reports whether rel or any of its ancestor directories
// matches an exclude pattern.
func cargoExcluded(rel string, patterns []string) bool {
	for d := cleanCargoGlob(rel); d != "." && d != "/"; d = path.Dir(d) {
		for _, pat := range patterns {
			if cargoGlobMatch(pat, d) {
				return true
			}
		}
	}
	return false
}

// cleanCargoGlob strips leading "./" and trailing "/" and cleans pattern
// for matching workspace-relative paths.
func cleanCargoGlob(pattern string) string {
	p := strings.TrimPrefix(pattern, "./")
	p = strings.TrimSuffix(p, "/")
	return path.Clean(p)
}

// cargoGlobMatch matches a Cargo workspace member/exclude glob pattern
// against a workspace-relative directory path. A "**" segment matches
// zero or more path segments, except a trailing "/**", which requires
// at least one segment (matching Cargo's glob crate). Other segments
// support "*", "?", and "[...]"/"[!...]" character classes.
func cargoGlobMatch(pattern, rel string) bool {
	pats := strings.Split(cleanCargoGlob(pattern), "/")
	segs := strings.Split(cleanCargoGlob(rel), "/")

	m, n := len(pats), len(segs)
	dp := make([][]bool, m+1)
	for i := range dp {
		dp[i] = make([]bool, n+1)
	}
	dp[0][0] = true
	for i := 1; i <= m; i++ {
		if pats[i-1] == "**" && (i != m || m == 1) {
			dp[i][0] = dp[i-1][0]
		}
	}

	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if pats[i-1] == "**" {
				if i == m && m > 1 {
					dp[i][j] = dp[i-1][j-1] || dp[i][j-1]
				} else {
					dp[i][j] = dp[i-1][j] || dp[i][j-1]
				}
			} else if dp[i-1][j-1] && cargoMatchSegment(pats[i-1], segs[j-1]) {
				dp[i][j] = true
			}
		}
	}

	return dp[m][n]
}

// cargoMatchSegment matches a single Cargo glob segment against seg using
// path.Match. It supports "*", "?", "[...]"/"[!...]" character classes
// (including ranges and literal "]", "^", and "-"), and literal "\";
// unclosed or otherwise invalid patterns return false.
func cargoMatchSegment(pat, seg string) bool {
	var b strings.Builder
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '[':
			j := i + 1
			negated := false
			if j < len(pat) && pat[j] == '!' {
				negated = true
				j++
			}
			// A leading ']' right after '[' or '[!' is a literal member
			// of the class in Cargo's glob crate.
			firstLiteral := false
			if j < len(pat) && pat[j] == ']' {
				firstLiteral = true
				j++
			}
			end := strings.IndexByte(pat[j:], ']')
			if end < 0 {
				return false
			}
			body := pat[j : j+end]
			b.WriteByte('[')
			if negated {
				b.WriteByte('^')
			}
			if firstLiteral {
				b.WriteString(`\]`)
			}
			startsWithCaret := strings.HasPrefix(body, "^")
			if startsWithCaret {
				b.WriteString(`\^`)
				body = body[1:]
			}
			if !firstLiteral && !startsWithCaret && strings.HasPrefix(body, "-") {
				b.WriteString(`\-`)
				body = body[1:]
			}
			trailingDash := strings.HasSuffix(body, "-")
			if trailingDash {
				body = body[:len(body)-1]
			}
			b.WriteString(strings.ReplaceAll(body, `\`, `\\`))
			if trailingDash {
				b.WriteString(`\-`)
			}
			b.WriteByte(']')
			i = j + end
		default:
			b.WriteByte(c)
		}
	}

	ok, err := path.Match(b.String(), seg)
	return err == nil && ok
}

// parseCargoDep parses a single Cargo.toml dependency entry (a version
// string or an inline/standard table).
func parseCargoDep(raw any) cargoDep {
	switch v := raw.(type) {
	case string:
		return cargoDep{
			hasVersion: strings.TrimSpace(v) != "",
			ok:         true,
		}
	case map[string]any:
		d := cargoDep{ok: true}
		if pkg, exists := v["package"]; exists {
			s, ok := pkg.(string)
			if !ok {
				return cargoDep{}
			}
			d.pkg = s
		}
		if ver, exists := v["version"]; exists {
			s, ok := ver.(string)
			if !ok {
				return cargoDep{}
			}
			d.hasVersion = strings.TrimSpace(s) != ""
		}
		if ws, exists := v["workspace"]; exists {
			b, ok := ws.(bool)
			if !ok {
				return cargoDep{}
			}
			d.workspace = b
		}
		for _, k := range []string{"path", "git", "registry", "registry-index"} {
			if _, exists := v[k]; exists {
				d.nonCratesIO = true
				break
			}
		}
		return d
	default:
		return cargoDep{}
	}
}

// cargoPackageEdition returns pkg's effective Rust edition, resolving
// edition = { workspace = true } through ws when present.
func cargoPackageEdition(pkg, ws *cargoManifest) string {
	if pkg.Package == nil {
		return ""
	}
	switch v := pkg.Package.Edition.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		wsFlag, ok := v["workspace"].(bool)
		if !ok || !wsFlag || ws == nil || ws.Workspace == nil || ws.Workspace.Package == nil {
			return ""
		}
		return strings.TrimSpace(ws.Workspace.Package.Edition)
	default:
		return ""
	}
}

// isModernRustEdition reports whether ed is a known Rust edition 2018 or
// newer; edition 2015 and missing/unknown editions are treated as unknown.
func isModernRustEdition(ed string) bool {
	switch ed {
	case "2018", "2021", "2024":
		return true
	default:
		return false
	}
}

// cargoAllowsStdRoot reports whether std/core/alloc paths in from may be
// resolved with edition 2018+ rules: true when no Cargo.toml package
// governs from, or when the nearest package uses a known modern edition
// (2018+). Edition 2015 and invalid/missing editions return false.
func (r *related) cargoAllowsStdRoot(from string) bool {
	pkgDir, pkg := r.nearestCargoPackage(from)
	if pkg == nil {
		return true
	}
	_, ws, _ := r.cargoWorkspaceRoot(pkgDir, pkg)
	return isModernRustEdition(cargoPackageEdition(pkg, ws))
}

// isCargoBuildScript reports whether from is the build script of pkg at
// pkgDir (build.rs by default, [package] build when set, or never when
// build = false).
func isCargoBuildScript(pkgDir string, pkg *cargoManifest, from string) bool {
	rel, ok := relUnder(pkgDir, from)
	if !ok {
		return false
	}
	if pkg.Package == nil || pkg.Package.Build == nil {
		return rel == "build.rs"
	}
	switch b := pkg.Package.Build.(type) {
	case bool:
		return b && rel == "build.rs"
	case string:
		return rel == cleanCargoGlob(b)
	default:
		return false
	}
}

// cargoReplaceCrate returns the Cargo crate name referenced by a [replace]
// spec key such as "foo:1.0.0", "foo@1.0.0", or "https://...#foo@1.0.0".
func cargoReplaceCrate(spec string) string {
	if _, after, ok := strings.Cut(spec, "#"); ok {
		spec = after
	}
	if i := strings.IndexAny(spec, ":@"); i >= 0 {
		spec = spec[:i]
	}
	return strings.TrimSpace(spec)
}

// cargoCrates returns the crates.io dependencies visible to from, mapping
// the Rust crate identifier (hyphens replaced by underscores) to the
// Cargo.toml crate name (after package = renames). Path, git, alternate
// registry, patched, replaced, workspace-member, self and standard crates
// are excluded, as are edition 2015 packages, invalid unversioned table
// entries, and any identifier with conflicting declarations.
// Build scripts see only build-dependencies; other files see only
// dependencies and dev-dependencies.
func (r *related) cargoCrates(from string) map[string]string {
	pkgDir, pkg := r.nearestCargoPackage(from)
	if pkg == nil {
		return map[string]string{}
	}

	buildScript := isCargoBuildScript(pkgDir, pkg, from)
	cacheKey := pkgDir
	if buildScript {
		cacheKey += "\x00build"
	}

	if r.cargoDeps == nil {
		r.cargoDeps = map[string]map[string]string{}
	}
	if cached, ok := r.cargoDeps[cacheKey]; ok {
		return cached
	}

	wsDir, ws, hasWS := r.cargoWorkspaceRoot(pkgDir, pkg)
	if !isModernRustEdition(cargoPackageEdition(pkg, ws)) {
		empty := map[string]string{}
		r.cargoDeps[cacheKey] = empty
		return empty
	}

	ownNames := map[string]bool{}
	excluded := map[string]bool{}
	if pkg.Package != nil && pkg.Package.Name != "" {
		n := rustCrateIdent(pkg.Package.Name)
		ownNames[n] = true
		excluded[n] = true
	}
	if pkg.Lib != nil && pkg.Lib.Name != "" {
		n := rustCrateIdent(pkg.Lib.Name)
		ownNames[n] = true
		excluded[n] = true
	}
	if hasWS {
		for m := range r.cargoWorkspaceMembers(wsDir, ws) {
			excluded[m] = true
		}
	}

	patched := map[string]bool{}
	markPatches := func(m *cargoManifest) {
		if m == nil || m.invalid {
			return
		}
		for key, raw := range m.Patch["crates-io"] {
			d := parseCargoDep(raw)
			if !d.ok || d.nonCratesIO {
				patched[rustCrateIdent(key)] = true
				if d.pkg != "" {
					patched[rustCrateIdent(d.pkg)] = true
				}
			}
		}
		for spec, raw := range m.Replace {
			d := parseCargoDep(raw)
			if !d.ok || d.nonCratesIO {
				if name := cargoReplaceCrate(spec); name != "" {
					patched[rustCrateIdent(name)] = true
				}
				if d.pkg != "" {
					patched[rustCrateIdent(d.pkg)] = true
				}
			}
		}
	}
	if hasWS {
		markPatches(ws)
	} else {
		markPatches(pkg)
	}

	out := map[string]string{}
	conflict := map[string]bool{}
	record := func(ident, crateName string, exclude bool) {
		if ident == "" || conflict[ident] {
			return
		}
		if exclude || crateName == "" {
			delete(out, ident)
			conflict[ident] = true
			return
		}
		if prev, seen := out[ident]; seen && prev != crateName {
			delete(out, ident)
			conflict[ident] = true
			return
		}
		out[ident] = crateName
	}

	addSection := func(deps map[string]any) {
		for _, key := range slices.Sorted(maps.Keys(deps)) {
			ident := rustCrateIdent(key)
			d := parseCargoDep(deps[key])
			if !d.ok {
				record(ident, "", true)
				continue
			}

			crateName := key
			if d.pkg != "" {
				crateName = d.pkg
			}
			nonCratesIO := d.nonCratesIO
			hasVersion := d.hasVersion

			if d.workspace {
				if !hasWS || ws.Workspace == nil {
					record(ident, "", true)
					continue
				}
				wsKey := key
				if d.pkg != "" {
					wsKey = d.pkg
				}
				rawWS, ok := ws.Workspace.Dependencies[wsKey]
				if !ok {
					record(ident, "", true)
					continue
				}
				wd := parseCargoDep(rawWS)
				if !wd.ok || wd.workspace {
					record(ident, "", true)
					continue
				}
				nonCratesIO = nonCratesIO || wd.nonCratesIO
				hasVersion = wd.hasVersion
				if wd.pkg != "" {
					crateName = wd.pkg
				} else {
					crateName = wsKey
				}
			}

			normCrate := rustCrateIdent(crateName)
			exclude := nonCratesIO ||
				!hasVersion ||
				rustStdCrates[ident] || rustStdCrates[normCrate] ||
				excluded[normCrate] ||
				(!buildScript && ownNames[ident]) ||
				patched[normCrate]
			record(ident, crateName, exclude)
		}
	}

	if buildScript {
		addSection(pkg.BuildDependencies)
		for _, target := range slices.Sorted(maps.Keys(pkg.Target)) {
			addSection(pkg.Target[target].BuildDependencies)
		}
	} else {
		addSection(pkg.Dependencies)
		addSection(pkg.DevDependencies)
		for _, target := range slices.Sorted(maps.Keys(pkg.Target)) {
			t := pkg.Target[target]
			addSection(t.Dependencies)
			addSection(t.DevDependencies)
		}
	}

	r.cargoDeps[cacheKey] = out
	return out
}

// cargoCrate returns the Cargo.toml crate name for the Rust crate
// identifier ident visible from file from, if it is a crates.io
// dependency.
func (r *related) cargoCrate(from, ident string) (string, bool) {
	if rustStdCrates[ident] {
		return "", false
	}
	name, ok := r.cargoCrates(from)[ident]
	return name, ok
}

// Cargo.lock parsing and dependency-edge resolution.

const (
	cratesIOGitSource    = "registry+https://github.com/rust-lang/crates.io-index"
	cratesIOSparseSource = "sparse+https://index.crates.io/"
)

// isCratesIOSource reports whether source names crates.io's git or sparse index.
func isCratesIOSource(source string) bool {
	return source == cratesIOGitSource || source == cratesIOSparseSource
}

// cargoLockPkg is one [[package]] entry from Cargo.lock.
type cargoLockPkg struct {
	Name         string   `toml:"name"`
	Version      string   `toml:"version"`
	Source       string   `toml:"source"`
	Checksum     string   `toml:"checksum"`
	Dependencies []string `toml:"dependencies"`
}

// cargoLock holds a parsed Cargo.lock indexed by package name.
type cargoLock struct {
	Packages []cargoLockPkg `toml:"package"`
	byName   map[string][]*cargoLockPkg
}

var (
	cargoCrateName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	cargoCrateVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// validCargoCrate reports whether name and version are plain crates.io
// directory components with no path traversal.
func validCargoCrate(name, version string) bool {
	return cargoCrateName.MatchString(name) &&
		cargoCrateVersion.MatchString(version) &&
		!strings.Contains(name, "..") &&
		!strings.Contains(version, "..")
}

// parseCargoLockDep parses a Cargo.lock dependencies entry:
//   - "name"
//   - "name version"
//   - "name version (source)"
func parseCargoLockDep(entry string) (name, version, source string) {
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

// loadCargoLock reads, parses and caches the Cargo.lock at p.
func (l *libraryLookup) loadCargoLock(p string) *cargoLock {
	if l.cargoLocks == nil {
		l.cargoLocks = map[string]*cargoLock{}
	}
	if cached, ok := l.cargoLocks[p]; ok {
		return cached
	}
	l.cargoLocks[p] = nil

	src, err := l.r.read(p)
	if err != nil {
		return nil
	}

	var lock cargoLock
	if err := toml.Unmarshal(src, &lock); err != nil {
		return nil
	}
	lock.byName = map[string][]*cargoLockPkg{}
	for i := range lock.Packages {
		pkg := &lock.Packages[i]
		if pkg.Name != "" {
			lock.byName[pkg.Name] = append(lock.byName[pkg.Name], pkg)
		}
	}

	l.cargoLocks[p] = &lock
	return &lock
}

// cargoConfigReplacesCratesIO reports whether a Cargo config TOML document is
// malformed or replaces crates-io with another source.
func cargoConfigReplacesCratesIO(src []byte) bool {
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

// cargoVendored reports whether any .cargo/config.toml or .cargo/config
// between startDir and the repository root (or wsDir when outside), or
// $CARGO_HOME/config.toml or $CARGO_HOME/config, replaces crates-io with
// another source.
func (l *libraryLookup) cargoVendored(startDir, wsDir string) bool {
	dirs := []string{}
	for d := startDir; ; d = path.Dir(d) {
		dirs = append(dirs, d)
		if d == "." || d == "/" {
			break
		}
	}
	if wsDir != "" && !slices.Contains(dirs, wsDir) {
		dirs = append(dirs, wsDir)
	}

	for _, d := range dirs {
		for _, cfg := range []string{".cargo/config", ".cargo/config.toml"} {
			src, err := l.r.read(path.Join(d, cfg))
			if err != nil {
				continue
			}
			if cargoConfigReplacesCratesIO(src) {
				return true
			}
			break
		}
	}

	if l.cargoHome != "" {
		for _, cfg := range []string{"config", "config.toml"} {
			p := filepath.Join(l.cargoHome, cfg)
			if _, err := os.Lstat(p); err != nil {
				continue
			}
			src, ok := readInside(l.cargoHome, p)
			if !ok || cargoConfigReplacesCratesIO(src) {
				return true
			}
			break
		}
	}

	return false
}

// cargoLockFor returns the Cargo.lock governing from, the parsed lockfile,
// and the unique local [[package]] entry for from's crate.
func (l *libraryLookup) cargoLockFor(from string) (lockPath string, lock *cargoLock, rootPkg *cargoLockPkg) {
	pkgDir, pkg := l.r.nearestCargoPackage(from)
	if pkg == nil || pkg.Package == nil || pkg.Package.Name == "" {
		return "", nil, nil
	}

	wsDir, _, hasWS := l.r.cargoWorkspaceRoot(pkgDir, pkg)
	if l.cargoVendored(pkgDir, wsDir) {
		return "", nil, nil
	}

	if hasWS {
		p := path.Join(wsDir, "Cargo.lock")
		if lk := l.loadCargoLock(p); lk != nil {
			lockPath, lock = p, lk
		}
	} else {
		p := path.Join(pkgDir, "Cargo.lock")
		if lk := l.loadCargoLock(p); lk != nil {
			lockPath, lock = p, lk
		}
	}
	if lock == nil {
		return "", nil, nil
	}

	var locals []*cargoLockPkg
	for _, p := range lock.byName[pkg.Package.Name] {
		if p.Source == "" {
			locals = append(locals, p)
		}
	}
	if len(locals) != 1 {
		return "", nil, nil
	}

	return lockPath, lock, locals[0]
}

// resolveCargoLockDep resolves pkgName through parent's dependencies list
// in lock. Returns nil if missing, ambiguous, non-crates.io, or invalid.
func resolveCargoLockDep(lock *cargoLock, parent *cargoLockPkg, pkgName string) *cargoLockPkg {
	if lock == nil || parent == nil || pkgName == "" {
		return nil
	}

	var matched []*cargoLockPkg
	seen := map[*cargoLockPkg]bool{}
	cands := lock.byName[pkgName]
	for _, entry := range parent.Dependencies {
		name, ver, src := parseCargoLockDep(entry)
		if name != pkgName {
			continue
		}
		if ver == "" {
			if len(cands) != 1 {
				return nil
			}
			p := cands[0]
			if !seen[p] {
				seen[p] = true
				matched = append(matched, p)
			}
			continue
		}
		var edgeMatches []*cargoLockPkg
		for _, p := range cands {
			if p.Version == ver && (src == "" || p.Source == src) {
				edgeMatches = append(edgeMatches, p)
			}
		}
		if len(edgeMatches) != 1 {
			return nil
		}
		p := edgeMatches[0]
		if !seen[p] {
			seen[p] = true
			matched = append(matched, p)
		}
	}

	if len(matched) != 1 {
		return nil
	}
	p := matched[0]
	if !isCratesIOSource(p.Source) || !validCargoCrate(p.Name, p.Version) {
		return nil
	}
	return p
}

// cargoPkgChanged reports whether the change adds or re-pins the Cargo crate name.
func (l *libraryLookup) cargoPkgChanged(name string) bool {
	return l.pkgChanged(name) || l.pkgChanged(pinName(name, true))
}
