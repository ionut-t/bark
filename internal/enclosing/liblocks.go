package enclosing

import (
	"encoding/json"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Lockfiles: which versions of npm and Python packages the head of the
// change pins. Library code read from node_modules or a Python
// environment is shown only for a version the nearest lockfile pins: what
// is installed may be another commit's.

// npmLockfiles and pyLockfiles are the lockfiles looked for, in order, in
// each directory from a file's up to the repository's root. Python's
// requirements files come after them (see requirementsPinned).
var (
	npmLockfiles = []string{"package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"}
	pyLockfiles  = []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock"}
)

// dependencyFiles are the files whose added lines name packages the change
// adds or re-pins: lockfiles and manifests, and requirements files (see
// isRequirements).
var dependencyFiles = set(append(append([]string{"package.json", "pyproject.toml", "Pipfile", "setup.cfg", "setup.py"}, npmLockfiles...), pyLockfiles...)...)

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

// pinHashes returns the integrity hashes the lockfile nearest above the
// file from records for name at version (see hashes): an npm package's,
// or a Python distribution's when python.
func (l *libraryLookup) pinHashes(from, name, version string, python bool) []string {
	key := name + "@" + version
	if python {
		key = pinName(name, true) + "==" + version
	}
	var hs []string
	l.nearestPins(from, python, []string{name}, func(p string, _ pins) bool {
		for _, h := range l.lockHashes[p][key] {
			if !slices.Contains(hs, h) {
				hs = append(hs, h)
			}
		}
		return false
	})
	return hs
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
	switch base := path.Base(p); {
	case isRequirements(p):
		requirementsPins(src, ps, hs)
	case base == "package-lock.json", base == "npm-shrinkwrap.json":
		npmLockPins(src, ps, hs)
	case base == "pnpm-lock.yaml":
		pnpmLockPins(src, ps, hs)
	case base == "yarn.lock":
		yarnLockPins(src, ps, hs)
	case base == "bun.lock":
		bunLockPins(src, ps, hs)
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

// npmLockPins reads package-lock.json: "packages" keyed by install path
// (lockfile versions 2 and 3), or nested "dependencies" (version 1), with
// their integrity.
func npmLockPins(src []byte, ps pins, hs hashes) {
	var lock struct {
		Packages     map[string]struct{ Version, Integrity string }
		Dependencies map[string]json.RawMessage
	}
	if json.Unmarshal(src, &lock) != nil {
		return
	}

	for key, p := range lock.Packages {
		i := strings.LastIndex(key, "node_modules/")
		if i < 0 {
			continue // the root, or a workspace member
		}
		ps.add(key[i+len("node_modules/"):], p.Version)
		hs.add(key[i+len("node_modules/"):]+"@"+p.Version, p.Integrity)
	}

	var deps func(m map[string]json.RawMessage, depth int)
	deps = func(m map[string]json.RawMessage, depth int) {
		if depth > 50 {
			return
		}
		for name, raw := range m {
			var d struct {
				Version, Integrity string
				Dependencies       map[string]json.RawMessage
			}
			if json.Unmarshal(raw, &d) == nil {
				ps.add(name, d.Version)
				hs.add(name+"@"+d.Version, d.Integrity)
				deps(d.Dependencies, depth+1)
			}
		}
	}
	deps(lock.Dependencies, 0)
}

// pnpmLockPins reads pnpm-lock.yaml's packages and snapshots: keys
// /name@version (version 6), name@version (9) or /name/version (5), with
// any peer suffix after ( or _; a package's resolution line has its
// integrity.
func pnpmLockPins(src []byte, ps pins, hs hashes) {
	section, key := "", ""
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		if line != "" && line[0] != ' ' {
			section, key = strings.TrimSuffix(line, ":"), ""
			continue
		}
		if section != "packages" && section != "snapshots" {
			continue
		}
		if strings.HasPrefix(line, "   ") {
			if m := pnpmIntegrity.FindStringSubmatch(line); m != nil && key != "" {
				hs.add(key, m[1])
			}
			continue
		}
		key = ""
		if !strings.HasPrefix(line, "  ") || !strings.HasSuffix(line, ":") {
			continue
		}
		if name, version, ok := pnpmKey(strings.TrimSuffix(strings.TrimSpace(line), ":")); ok {
			ps.add(name, version)
			key = name + "@" + version
		}
	}
}

// pnpmIntegrity is a pnpm-lock.yaml resolution's integrity.
var pnpmIntegrity = regexp.MustCompile(`\bintegrity:\s*([^,}\s]+)`)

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
// the package, kept as yarn:<checksum>.
func yarnLockPins(src []byte, ps pins, hs hashes) {
	var names []string
	version := ""
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case line[0] != ' ':
			names, version = yarnHeaderNames(line), ""
		case strings.HasPrefix(line, "   "):
			// A field's own entries, such as dependencies': one named
			// version or integrity isn't the package's.
		default:
			f := strings.Fields(strings.TrimSpace(line))
			switch {
			case len(f) == 2 && (f[0] == "version" || f[0] == "version:"):
				version = strings.Trim(f[1], "\"")
				for _, n := range names {
					ps.add(n, f[1])
				}
			case len(f) == 2 && f[0] == "integrity" && version != "":
				for _, n := range names {
					hs.add(n+"@"+version, f[1])
				}
			case len(f) == 2 && f[0] == "checksum:" && version != "":
				for _, n := range names {
					hs.add(n+"@"+version, "yarn:"+strings.Trim(f[1], "\""))
				}
			}
		}
	}
}

// yarnHeaderNames returns the package names of a yarn.lock entry's header.
func yarnHeaderNames(header string) []string {
	var out []string
	for spec := range strings.SplitSeq(strings.TrimSuffix(header, ":"), ",") {
		spec = strings.Trim(strings.TrimSpace(spec), "\"")
		if i := strings.LastIndex(spec, "@"); i > 0 && !slices.Contains(out, spec[:i]) {
			out = append(out, spec[:i])
		}
	}
	return out
}

// bunLockPins reads bun.lock (JSON with trailing commas): "packages",
// each an array whose first element is name@version and whose last, for
// a registry package, its integrity.
func bunLockPins(src []byte, ps pins, hs hashes) {
	var lock struct{ Packages map[string][]json.RawMessage }
	if json.Unmarshal(stripJSONC(src), &lock) != nil {
		return
	}
	for _, p := range lock.Packages {
		var id string
		if len(p) == 0 || json.Unmarshal(p[0], &id) != nil {
			continue
		}
		if i := strings.LastIndex(id, "@"); i > 0 {
			ps.add(id[:i], id[i+1:])
			var integrity string
			if len(p) > 1 && json.Unmarshal(p[len(p)-1], &integrity) == nil && strings.HasPrefix(integrity, "sha") {
				hs.add(id, integrity)
			}
		}
	}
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
// extras, the version.
var requirement = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*===?\s*([A-Za-z0-9.+!_-]+)\s*(?:[;#\\].*)?$`)

// requirementsPins reads a requirements.txt's == pins, and their
// --hash options (pip-compile --generate-hashes), on continued lines too.
func requirementsPins(src []byte, ps pins, hs hashes) {
	joined := strings.ReplaceAll(strings.ReplaceAll(string(src), "\r\n", "\n"), "\\\n", " ")
	for line := range strings.SplitSeq(joined, "\n") {
		line = strings.TrimSpace(line)
		spec := line
		if i := strings.Index(spec, " --"); i >= 0 {
			spec = spec[:i]
		}
		if m := requirement.FindStringSubmatch(strings.TrimSpace(spec)); m != nil {
			ps.add(pinName(m[1], true), m[2])
			for _, h := range requirementHash.FindAllStringSubmatch(line, -1) {
				hs.add(pinName(m[1], true)+"=="+m[2], h[1])
			}
		}
	}
}

// requirementHash is a requirements line's --hash option.
var requirementHash = regexp.MustCompile(`--hash[=\s]+(sha256:[0-9a-f]{64})`)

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
// names no package), and every word on a line it deletes from one (a
// deleted lockfile's packages fall back to another's pins). It errs
// towards more: a package wrongly in it only loses its doc comments.
func (l *libraryLookup) changedPackages(diff string) map[string]bool {
	out := map[string]bool{}
	mark := func(s string) {
		s = strings.Trim(s, "\"'/")
		if i := strings.LastIndex(s, "node_modules/"); i >= 0 {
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

	for p, lines := range addedLines(diff) {
		if !isDependencyFile(p) {
			continue
		}

		src, err := l.r.read(p)
		if err != nil {
			continue
		}
		all := strings.Split(string(src), "\n")
		for n := range lines {
			if n < 1 || n > len(all) {
				continue
			}
			for _, w := range dependencyWord.FindAllString(all[n-1], -1) {
				mark(w)
			}
			for _, w := range entryNames(p, all, n-1) {
				mark(w)
			}
		}
	}

	for p, lines := range deletedLines(diff) {
		if !isDependencyFile(p) {
			continue
		}
		for _, line := range lines {
			for _, w := range dependencyWord.FindAllString(line, -1) {
				mark(w)
			}
		}
	}

	return out
}

// deletedLines returns, per file on the diff's old side, the text of the
// lines it deletes.
func deletedLines(diff string) map[string][]string {
	out := map[string][]string{}
	var file string
	inHunk := false
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, inHunk = "", false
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

// entryNames returns the package names of the lockfile entry line i of
// lines (of the dependency file p) is in: a TOML lockfile's [[package]]
// name; a requirements file's first line of the requirement a continued
// line is part of; else the keys of the lines it is nested in, each above
// and indented less than the one before (a Pipfile.lock hash is in
// "hashes", in its package's key).
func entryNames(p string, lines []string, i int) []string {
	base := path.Base(p)
	if isRequirements(p) {
		j := i
		for j > 0 && strings.HasSuffix(strings.TrimRight(lines[j-1], " \t\r"), "\\") {
			j--
		}
		if j == i {
			return nil
		}
		return dependencyWord.FindAllString(lines[j], -1)
	}
	if base == "uv.lock" || base == "poetry.lock" || base == "pdm.lock" {
		for j := i; j >= 0; j-- {
			if strings.TrimSpace(lines[j]) != "[[package]]" {
				continue
			}
			for _, l := range lines[j+1 : i+1] {
				if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == "name" {
					return []string{strings.Trim(strings.TrimSpace(v), "\"'")}
				}
			}
			return nil
		}
		return nil
	}

	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }
	var out []string
	own := indent(lines[i])
	for j := i - 1; j >= 0 && own > 0; j-- {
		if strings.TrimSpace(lines[j]) == "" || indent(lines[j]) >= own {
			continue
		}
		own = indent(lines[j])
		key := strings.TrimSpace(lines[j])
		key = strings.TrimSuffix(strings.TrimSuffix(key, "{"), " ")
		key = strings.TrimSuffix(key, ":")
		if base == "yarn.lock" {
			out = append(out, yarnHeaderNames(key)...)
			continue
		}
		out = append(out, dependencyWord.FindAllString(key, -1)...)
	}
	return out
}
