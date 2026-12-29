package enclosing

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/stretchr/testify/assert"
)

// libraryCallsIn returns the calls LibraryPieces looks up for diff.
func libraryCallsIn(t *testing.T, diff string, repo fakeRepo) []library.Call {
	t.Helper()
	return newLibraryCore(t.Context(), diff, repo).Calls(diff)
}

func libraryCalls(t *testing.T, repo fakeRepo, p, line string) []string {
	t.Helper()
	n := lineOf(t, repo[p], line)
	var out []string
	for _, c := range libraryCallsIn(t, addDiff(repo, p, n, n), repo) {
		out = append(out, fmt.Sprintf("%s:%d %s %s %q method=%t%s", c.Path, c.Line, c.Lang, c.Call, c.Package, c.Method, typeSuffix(c.Type)))
	}
	return out
}

func typeSuffix(t string) string {
	if t == "" {
		return ""
	}
	return " type=" + t
}

func TestLibraryCalls_Go(t *testing.T) {
	const storeGo = "package store\n\nfunc Open() int {\n\treturn 1\n}\n"
	tests := []struct {
		name, body string
		want       []string
	}{
		{name: "a module's function", body: "_ = klog.NewContext(ctx, nil)", want: []string{`app/app.go:19 go klog.NewContext "k8s.io/klog/v2" method=false`}},
		{name: "a standard library function", body: "_ = strings.ToUpper(\"a\")", want: []string{`app/app.go:19 go strings.ToUpper "strings" method=false`}},
		{name: "a method of a package var of a module's type", body: "mu.RLock()", want: []string{`app/app.go:19 go mu.RLock "sync" method=true type=RWMutex`}},
		{name: "a method of a field of a module's type", body: "_ = s.Log.WithValues(\"a\", 1)", want: []string{`app/app.go:19 go s.Log.WithValues "k8s.io/klog/v2" method=true type=Logger`}},
		{name: "a repository package's function", body: "_ = store.Open()"},
		{name: "a method of a repository type", body: "s.Run(ctx)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := "package app\n\nimport (\n\t\"strings\"\n\t\"sync\"\n\n\t\"k8s.io/klog/v2\"\n\n\t\"example.com/m/store\"\n)\n\nvar mu sync.RWMutex\n\ntype Server struct {\n\tLog klog.Logger\n}\n\nfunc (s *Server) Run(ctx any) {\n\t" + tt.body + "\n}\n"
			repo := fakeRepo{"go.mod": "module example.com/m\n", "store/store.go": storeGo, "app/app.go": app}
			got := libraryCalls(t, repo, "app/app.go", tt.body)

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestLibraryCalls_TypeScript(t *testing.T) {
	const pkg = `{"dependencies": {"ics": "^3.0.0", "express": "^5.0.0"}}`
	const util = "export function format(x: string) {\n  return x;\n}\n"
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a named import from a package",
			code: "import { createEvent } from \"ics\";\n\nexport function run() {\n  return createEvent({});\n}\n",
			line: "createEvent({})",
			want: []string{`src/run.ts:4 ts createEvent "ics" method=false`},
		},
		{
			name: "a namespace import's function",
			code: "import * as fs from \"node:fs\";\n\nexport function run() {\n  return fs.readFileSync(\"a\");\n}\n",
			line: "fs.readFileSync",
			want: []string{`src/run.ts:4 ts fs.readFileSync "node:fs" method=false`},
		},
		{
			name: "a member of a default import",
			code: "import express from \"express\";\n\nexport function run() {\n  return express.static(\"a\");\n}\n",
			line: "express.static",
			want: []string{`src/run.ts:4 ts express.static "express" method=true`},
		},
		{
			name: "a package spelled with an escape",
			code: "import { createEvent } from \"\\u0069cs\";\n\nexport function run() {\n  return createEvent({});\n}\n",
			line: "createEvent({})",
			want: []string{`src/run.ts:4 ts createEvent "ics" method=false`},
		},
		{
			name: "a type from a module path that doesn't decode",
			code: "import { Cal } from \"\\1\";\n\nexport function run(c: Cal) {\n  return c.add({});\n}\n",
			line: "c.add",
		},
		{
			name: "a method of what awaiting a package's value gives",
			code: "import client from \"ics\";\n\nexport async function run() {\n  return (await client).add({});\n}\n",
			line: "(await client).add",
		},
		{
			name: "a repository module's function",
			code: "import { format } from \"./util\";\n\nexport function run() {\n  return format(\"a\");\n}\n",
			line: "format(\"a\")",
		},
		{
			name: "a parameter named like an import",
			code: "import { createEvent } from \"ics\";\n\nexport function run(createEvent: () => void) {\n  return createEvent();\n}\n",
			line: "return createEvent()",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"package.json": pkg, "src/util.ts": util, "src/run.ts": tt.code}

			got := libraryCalls(t, repo, "src/run.ts", tt.line)

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestLibraryCalls_Python(t *testing.T) {
	const store = "def load(x):\n    return x\n"
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a module's function",
			code: "import requests\n\n\ndef run(u):\n    return requests.get(u)\n",
			line: "requests.get(u)",
			want: []string{`app/run.py:5 python requests.get "requests" method=false`},
		},
		{
			name: "a name imported from a package",
			code: "from confluent_kafka import Consumer\n\n\ndef run(conf):\n    return Consumer(conf)\n",
			line: "Consumer(conf)",
			want: []string{`app/run.py:5 python Consumer "confluent_kafka" method=false`},
		},
		{
			name: "a method of a value of a package's class",
			code: "from arroyo import StreamProcessor\n\n\ndef run():\n    p = StreamProcessor()\n    p.run()\n",
			line: "p.run()",
			want: []string{`app/run.py:6 python p.run "arroyo" method=true type=StreamProcessor`},
		},
		{
			// Which of two Loggers declares warn can't be told, so no
			// package's declaration is shown for it.
			name: "a method of a field of two packages' classes of one name",
			code: "import lib_b\nfrom lib_a import Logger\n\n\nclass Server:\n    def __init__(self):\n        self.log = Logger()\n\n    def reset(self):\n        self.log = lib_b.Logger()\n\n    def run(self):\n        self.log.warn()\n",
			line: "self.log.warn()",
			want: []string{`app/run.py:13 python self.log.warn "" method=true`},
		},
		{
			name: "a repository module's function",
			code: "from app.store import load\n\n\ndef run(x):\n    return load(x)\n",
			line: "load(x)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"app/__init__.py": "", "app/store.py": store, "app/run.py": tt.code}

			got := libraryCalls(t, repo, "app/run.py", tt.line)

			assert.Equal(t, tt.want, got)
		})
	}
}

// A library call carries what the calling file's imports bind the names
// it is looked up by: each dotted prefix of the call, and its receiver's
// type. A name no import binds, or two bind differently, isn't there.
func TestLibraryCalls_Imports(t *testing.T) {
	tests := []struct {
		name, path, code, line string
		want                   map[string]library.Import
	}{
		{
			name: "a Python module imported under an alias",
			path: "app/run.py",
			code: "import requests as rq\n\nrq.get(\"u\")\n",
			line: "rq.get",
			want: map[string]library.Import{"rq": {Module: "requests"}},
		},
		{
			name: "a Python name from a module",
			path: "app/run.py",
			code: "from requests import get\n\nget(\"u\")\n",
			line: "get(",
			want: map[string]library.Import{"get": {Module: "requests", Name: "get"}},
		},
		{
			name: "each dotted prefix of a Python call",
			path: "app/run.py",
			code: "import requests\nimport requests.api\n\nrequests.api.get(\"u\")\n",
			line: "requests.api.get",
			want: map[string]library.Import{
				"requests":     {Module: "requests"},
				"requests.api": {Module: "requests.api"},
			},
		},
		{
			name: "a Python receiver's class",
			path: "app/run.py",
			code: "from confluent_kafka import Consumer as KC\n\nc = KC({})\nc.poll(1.0)\n",
			line: "c.poll",
			want: map[string]library.Import{"KC": {Module: "confluent_kafka", Name: "Consumer"}},
		},
		{
			name: "a Python name two imports bind",
			path: "app/run.py",
			code: "from requests import get\n\n\ndef run(u):\n    from requests import post as get\n    return get(u)\n",
			line: "return get(u)",
			want: map[string]library.Import{},
		},
		{
			name: "a TypeScript namespace import",
			path: "src/run.ts",
			code: "import * as ics from \"ics\";\n\nics.createEvent({});\n",
			line: "ics.createEvent",
			want: map[string]library.Import{"ics": {Module: "ics", Name: "*"}},
		},
		{
			name: "a TypeScript receiver's class imported under an alias",
			path: "src/run.ts",
			code: "import { Calendar as Cal } from \"ics\";\n\nexport function run(c: Cal) {\n  c.add({});\n}\n",
			line: "c.add",
			want: map[string]library.Import{"Cal": {Module: "ics", Name: "Calendar"}},
		},
		{
			name: "a TypeScript default import's member",
			path: "src/run.ts",
			code: "import express from \"express\";\n\nexpress.static(\"a\");\n",
			line: "express.static",
			want: map[string]library.Import{"express": {Module: "express", Name: "default"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"app/__init__.py": "",
				"package.json":    `{"dependencies": {"ics": "^3.0.0", "express": "^5.0.0"}}`,
				tt.path:           tt.code,
			}
			n := lineOf(t, tt.code, tt.line)

			calls := libraryCallsIn(t, addDiff(repo, tt.path, n, n), repo)

			assert.Len(t, calls, 1)
			for _, c := range calls {
				assert.Equal(t, tt.want, c.Imports)
			}
		})
	}
}

func TestLibraryCalls_Rust(t *testing.T) {
	const baseCargo = `[workspace]
members = ["crates/app", "crates/member"]

[workspace.dependencies]
ws-util = { package = "real-ws-util", version = "1.0" }

[package]
name = "root-app"
edition = "2021"

[dependencies]
serde_json = "1.0"
serde-yaml = "0.9"
my-yaml = { package = "serde-yaml", version = "0.9" }
tokio = "1.0"
other = "1.0"
a = "1.0"
b = "1.0"
local-dep = { path = "crates/member" }
git-dep = { git = "https://example.com/repo.git" }
reg-dep = { version = "1.0", registry = "corp" }
member = { path = "crates/member", version = "0.1" }
`
	const memberCargo = `[package]
name = "member"
edition = "2021"
`
	const appCargo = `[package]
name = "app"
edition = "2021"

[dependencies]
ws-util = { workspace = true }
`
	tests := []struct {
		name  string
		extra fakeRepo
		path  string
		code  string
		line  string
		want  []string
	}{
		// 1. Path calls
		{
			name: "path call",
			code: "fn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:2 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "leading colon path call",
			code: "fn run() {\n    ::serde_json::from_str(\"a\");\n}\n",
			line: "::serde_json::from_str",
			want: []string{`src/run.rs:2 rust ::serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "associated function path call",
			code: "fn run() {\n    tokio::sync::Mutex::new(1);\n}\n",
			line: "tokio::sync::Mutex::new",
			want: []string{`src/run.rs:2 rust tokio::sync::Mutex::new "tokio" method=false type=Mutex`},
		},
		{
			name: "turbofish path call",
			code: "fn run() {\n    serde_json::from_str::<serde_json::Value>(\"a\");\n}\n",
			line: "from_str::<",
			want: []string{`src/run.rs:2 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "turbofish associated function path call",
			code: "fn run() {\n    tokio::sync::Mutex::<i32>::new(1);\n}\n",
			line: "Mutex::<i32>::new",
			want: []string{`src/run.rs:2 rust tokio::sync::Mutex::new "tokio" method=false type=Mutex`},
		},
		{
			name: "turbofish associated function via use",
			code: "use tokio::sync::Mutex;\n\nfn run() {\n    Mutex::<i32>::new(1);\n}\n",
			line: "Mutex::<i32>::new",
			want: []string{`src/run.rs:4 rust Mutex::new "tokio" method=false type=Mutex`},
		},

		// 2. use declarations
		{
			name: "simple use import",
			code: "use serde_json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "aliased item use",
			code: "use serde_json::from_str as parse;\n\nfn run() {\n    parse(\"a\");\n}\n",
			line: "parse(\"a\")",
			want: []string{`src/run.rs:4 rust parse "serde_json" method=false`},
		},
		{
			name: "aliased crate use",
			code: "use serde_json as sj;\n\nfn run() {\n    sj::from_str(\"a\");\n}\n",
			line: "sj::from_str",
			want: []string{`src/run.rs:4 rust sj::from_str "serde_json" method=false`},
		},
		{
			name: "underscore alias binds nothing",
			code: "use serde_json::from_str as _;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "grouped use self",
			code: "use tokio::{self, sync::{self as s, Mutex, RwLock as Lock}, task::spawn};\n\nfn run() {\n    tokio::spawn(1);\n}\n",
			line: "tokio::spawn",
			want: []string{`src/run.rs:4 rust tokio::spawn "tokio" method=false`},
		},
		{
			name: "grouped use type",
			code: "use tokio::{self, sync::{self as s, Mutex, RwLock as Lock}, task::spawn};\n\nfn run() {\n    Mutex::new(1);\n}\n",
			line: "Mutex::new",
			want: []string{`src/run.rs:4 rust Mutex::new "tokio" method=false type=Mutex`},
		},
		{
			name: "grouped use aliased type",
			code: "use tokio::{self, sync::{self as s, Mutex, RwLock as Lock}, task::spawn};\n\nfn run() {\n    Lock::new(1);\n}\n",
			line: "Lock::new",
			want: []string{`src/run.rs:4 rust Lock::new "tokio" method=false type=RwLock`},
		},
		{
			name: "grouped use self as module alias",
			code: "use tokio::{self, sync::{self as s, Mutex, RwLock as Lock}, task::spawn};\n\nfn run() {\n    s::Mutex::new(1);\n}\n",
			line: "s::Mutex::new",
			want: []string{`src/run.rs:4 rust s::Mutex::new "tokio" method=false type=Mutex`},
		},
		{
			name: "grouped use nested function",
			code: "use tokio::{self, sync::{self as s, Mutex, RwLock as Lock}, task::spawn};\n\nfn run() {\n    spawn(1);\n}\n",
			line: "spawn(1)",
			want: []string{`src/run.rs:4 rust spawn "tokio" method=false`},
		},
		{
			name: "leading colon in use",
			code: "use ::serde_json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "leading colon in use list",
			code: "use ::{serde_json::from_str};\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "scoped self import",
			code: "use serde_json::self;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:4 rust serde_json::from_str "serde_json" method=false`},
		},

		// 3. Scoping of use
		{
			name: "use inside function body applies there",
			code: "fn run() {\n    use serde_json::from_str;\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:3 rust from_str "serde_json" method=false`},
		},
		{
			name: "use inside function body does not leak to sibling",
			code: "fn first() {\n    use serde_json::from_str;\n    from_str(\"a\");\n}\n\nfn second() {\n    from_str(\"b\");\n}\n",
			line: "from_str(\"b\")",
		},
		{
			name: "use inside inner block applies inside block",
			code: "fn run() {\n    {\n        use serde_json::from_str;\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "use inside inner block does not leak after block",
			code: "fn run() {\n    {\n        use serde_json::from_str;\n        from_str(\"a\");\n    }\n    from_str(\"b\");\n}\n",
			line: "from_str(\"b\")",
		},
		{
			name: "top level use applies inside impl method",
			code: "use serde_json::from_str;\n\nstruct S;\n\nimpl S {\n    fn run(&self) {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:7 rust from_str "serde_json" method=false`},
		},
		{
			name: "conflicting duplicate use in same scope is unknown",
			code: "#[cfg(unix)]\nuse a::f;\n#[cfg(windows)]\nuse b::f;\n\nfn run() {\n    f();\n}\n",
			line: "f()",
		},
		{
			name: "chained use aliases resolve to crate",
			code: "use serde_json as json;\nuse json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:5 rust from_str "serde_json" method=false`},
		},
		{
			name: "chained use alias to local crate is excluded",
			code: "use crate::local as serde_json;\nuse serde_json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "cyclic use aliases are unknown",
			code: "use a::b as a;\nuse a::f;\n\nfn run() {\n    f();\n}\n",
			line: "f()",
		},
		{
			name: "use in static initializer block applies inside block",
			code: "static RUN: fn() = {\n    use serde_json::from_str;\n    || {\n        from_str(\"a\");\n    }\n};\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "use in const block shadows top level use",
			code: "use serde_json::from_str;\n\nconst _: () = {\n    use crate::local::from_str;\n    from_str(\"a\");\n};\n",
			line: "from_str(\"a\")",
		},

		// 4. Inline mod x { ... }
		{
			name: "path call inside inline mod resolves in modern edition",
			code: "mod inner {\n    fn run() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:3 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "parent use is not inherited into inline mod",
			code: "use serde_json::from_str;\n\nmod inner {\n    fn run() {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "inline mod own use resolves inside inline mod",
			code: "mod tests {\n    use serde_json::from_str;\n    fn t() {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super glob resolves crate path when parent lacks name",
			code: "mod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:4 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super glob list resolves crate path",
			code: "mod tests {\n    use super::{*, helper};\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:4 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super glob blocked when parent declares mod of crate name",
			code: "mod serde_json;\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super glob blocked when parent defines inline mod of crate name",
			code: "mod serde_json {\n    pub fn from_str(_: &str) {}\n}\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super glob blocked when parent imports crate name",
			code: "use crate::local as serde_json;\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super glob blocked when parent has opaque glob",
			code: "use proptest::prelude::*;\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super glob blocked when parent has top-level use super glob",
			code: "use super::*;\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super glob ignores sibling inline mod before it",
			code: "mod first {\n    mod serde_json;\n}\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:8 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super glob ignores parent value fn of crate name",
			code: "fn serde_json() {}\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:6 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super glob still resolves when parent imports item from crate",
			code: "use serde_json::from_str;\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str(\"a\")",
			want: []string{`src/run.rs:6 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super glob keeps unqualified call unknown",
			code: "use serde_json::from_str;\n\nmod tests {\n    use super::*;\n    fn t() {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "nested inline mod use super glob resolves against enclosing inline mod",
			code: "mod outer {\n    mod inner {\n        use super::*;\n        fn t() {\n            serde_json::from_str(\"a\");\n        }\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:5 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "nested inline mod use super glob blocked by enclosing inline mod shadow",
			code: "mod outer {\n    mod serde_json;\n    mod inner {\n        use super::*;\n        fn t() {\n            serde_json::from_str(\"a\");\n        }\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "nested inline mod use super::super glob resolves to file root",
			code: "mod outer {\n    mod inner {\n        use super::super::*;\n        fn t() {\n            serde_json::from_str(\"a\");\n        }\n    }\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:5 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod use super::super glob escaping file stays unknown",
			code: "mod tests {\n    use super::super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "top-level use super glob stays unknown",
			code: "use super::*;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod crate glob stays unknown",
			code: "mod tests {\n    use proptest::prelude::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super::sub glob stays unknown",
			code: "mod tests {\n    use super::sub::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod leading colon bypasses glob in modern edition",
			code: "mod tests {\n    use super::*;\n    fn t() {\n        ::serde_json::from_str(\"a\");\n    }\n}\n",
			line: "::serde_json::from_str",
			want: []string{`src/run.rs:4 rust ::serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inline mod own mod shadow hides crate path",
			code: "mod tests {\n    mod serde_json;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "nested inline mod use resolves inside and does not leak out",
			code: "mod tests {\n    mod inner {\n        use serde_json::from_str;\n        fn t() {\n            from_str(\"a\");\n        }\n    }\n    fn outer() {\n        from_str(\"b\");\n    }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:5 rust from_str "serde_json" method=false`},
		},
		{
			name: "nested inline mod use does not leak to enclosing inline mod",
			code: "mod tests {\n    mod inner {\n        use serde_json::from_str;\n        fn t() {\n            from_str(\"a\");\n        }\n    }\n    fn outer() {\n        from_str(\"b\");\n    }\n}\n",
			line: "from_str(\"b\")",
		},
		{
			name: "use inside inline mod does not leak outside",
			code: "mod inner {\n    use serde_json::from_str;\n}\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "call outside inline mod still works",
			code: "mod inner {\n    use other::from_str;\n}\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:6 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "top level use after inline mod at start of file still works",
			code: "mod inner {\n    fn helper() {}\n}\nuse serde_json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:7 rust from_str "serde_json" method=false`},
		},
		{
			name: "top level fn shadow after inline mod at start of file still shadows",
			code: "mod inner {\n    fn helper() {}\n}\nuse serde_json::from_str;\nfn from_str(_: &str) {}\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "top level mod shadow after inline mod at start of file still shadows",
			code: "mod inner {\n    fn helper() {}\n}\nmod serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},

		// 5. Glob use
		{
			name: "glob use makes unqualified call unknown",
			code: "use serde_json::*;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "glob use makes associated function call unknown",
			code: "use tokio::sync::*;\n\nfn run() {\n    Mutex::new(1);\n}\n",
			line: "Mutex::new",
		},
		{
			name: "inner glob shadows top level explicit use",
			code: "use serde_json::from_str;\n\nfn run() {\n    use other::*;\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "explicit use in same scope wins over glob",
			code: "use ::serde_json::from_str;\nuse other::*;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:5 rust from_str "serde_json" method=false`},
		},
		{
			name: "explicit unprefixed use alongside opaque glob is unknown",
			code: "use serde_json::from_str;\nuse other::*;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "explicit unprefixed use inside inline mod with safe super glob resolves",
			code: "mod tests {\n    use super::*;\n    use serde_json::from_str;\n    fn t() {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:5 rust from_str "serde_json" method=false`},
		},
		{
			name: "explicit unprefixed use inside inline mod with parent mod shadow via super glob is unknown",
			code: "mod serde_json;\n\nmod tests {\n    use super::*;\n    use serde_json::from_str;\n    fn t() {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "alias in earlier sibling block does not affect later block use",
			code: "fn run() {\n    { use crate::local as serde_json; }\n    { use serde_json::from_str; from_str(\"a\"); }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:3 rust from_str "serde_json" method=false`},
		},
		{
			name: "mod shadow in earlier sibling block does not affect later block use",
			code: "fn run() {\n    { mod serde_json {} }\n    { use serde_json::from_str; from_str(\"a\"); }\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:3 rust from_str "serde_json" method=false`},
		},
		{
			name: "path call alongside top level glob is unknown",
			code: "use other::*;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "leading colon path call alongside top level glob still works",
			code: "use other::*;\n\nfn run() {\n    ::serde_json::from_str(\"a\");\n}\n",
			line: "::serde_json::from_str",
			want: []string{`src/run.rs:4 rust ::serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "edition 2015 package calls are unknown including leading colon",
			extra: fakeRepo{
				"Cargo.toml": "[package]\nname = \"old\"\nedition = \"2015\"\n\n[dependencies]\nserde_json = \"1.0\"\n",
			},
			code: "fn run() {\n    ::serde_json::from_str(\"a\");\n}\n",
			line: "::serde_json::from_str",
		},
		{
			name: "let chain binding shadows later operand in condition",
			code: "use serde_json::from_str;\n\nfn run(opt: Option<fn(&str) -> bool>) {\n    if let Some(from_str) = opt && from_str(\"a\") {\n        from_str(\"b\");\n    } else {\n        from_str(\"c\");\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "let chain binding shadows consequence body",
			code: "use serde_json::from_str;\n\nfn run(opt: Option<fn(&str) -> bool>) {\n    if let Some(from_str) = opt && from_str(\"a\") {\n        from_str(\"b\");\n    } else {\n        from_str(\"c\");\n    }\n}\n",
			line: "from_str(\"b\")",
		},
		{
			name: "let chain binding does not shadow else branch",
			code: "use serde_json::from_str;\n\nfn run(opt: Option<fn(&str) -> bool>) {\n    if let Some(from_str) = opt && from_str(\"a\") {\n        from_str(\"b\");\n    } else {\n        from_str(\"c\");\n    }\n}\n",
			line: "from_str(\"c\")",
			want: []string{`src/run.rs:7 rust from_str "serde_json" method=false`},
		},

		// 6. Shadowing
		{
			name: "let binding shadows use",
			code: "use serde_json::from_str;\n\nfn run() {\n    let from_str = get_fn();\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "let rhs is not shadowed by its own binding",
			code: "use serde_json::from_str;\n\nfn run() {\n    let from_str = from_str(\"a\");\n    from_str(\"b\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:4 rust from_str "serde_json" method=false`},
		},
		{
			name: "subsequent call after let shadowing is excluded",
			code: "use serde_json::from_str;\n\nfn run() {\n    let from_str = from_str(\"a\");\n    from_str(\"b\");\n}\n",
			line: "from_str(\"b\")",
		},
		{
			name: "function parameter shadows use",
			code: "use serde_json::from_str;\n\nfn run(from_str: fn(&str)) {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "closure parameter shadows use",
			code: "use serde_json::from_str;\n\nfn run() {\n    let f = |from_str| from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "for pattern shadows use",
			code: "use serde_json::from_str;\n\nfn run(xs: Vec<fn(&str)>) {\n    for from_str in xs {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "if let pattern shadows use",
			code: "use serde_json::from_str;\n\nfn run(opt: Option<fn(&str)>) {\n    if let Some(from_str) = opt {\n        from_str(\"a\");\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "match arm pattern shadows use",
			code: "use serde_json::from_str;\n\nfn run(opt: Option<fn(&str)>) {\n    match opt {\n        Some(from_str) => from_str(\"a\"),\n        None => {},\n    }\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "local fn shadows use",
			code: "use serde_json::from_str;\n\nfn run() {\n    fn from_str(_: &str) {}\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "top level fn shadows use",
			code: "use serde_json::from_str;\nfn from_str(_: &str) {}\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "local struct shadows use for associated fn",
			code: "use tokio::sync::Mutex;\n\nfn run() {\n    struct Mutex;\n    Mutex::new(1);\n}\n",
			line: "Mutex::new",
		},
		{
			name: "top level mod shadows crate path",
			code: "mod serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "leading colon bypasses top level mod shadow",
			code: "mod serde_json;\n\nfn run() {\n    ::serde_json::from_str(\"a\");\n}\n",
			line: "::serde_json::from_str",
			want: []string{`src/run.rs:4 rust ::serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "inner repo use shadows top level crate use",
			code: "use serde_json::from_str;\n\nfn run() {\n    use crate::local::from_str;\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "value parameter named like crate does not shadow path prefix",
			code: "fn run(serde_json: &str) {\n    serde_json::from_str(serde_json);\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:2 rust serde_json::from_str "serde_json" method=false`},
		},

		// 7. Exclusions
		{
			name: "std crate path excluded",
			code: "fn run() {\n    std::fs::read(\"a\");\n}\n",
			line: "std::fs::read",
		},
		{
			name: "core crate path excluded",
			code: "fn run(x: &mut i32) {\n    core::mem::take(x);\n}\n",
			line: "core::mem::take",
		},
		{
			name: "alloc crate path excluded",
			code: "fn run() {\n    alloc::vec::Vec::new();\n}\n",
			line: "alloc::vec::Vec::new",
		},
		{
			name: "proc_macro crate path excluded",
			code: "fn run() {\n    proc_macro::TokenStream::new();\n}\n",
			line: "proc_macro::TokenStream::new",
		},
		{
			name: "test crate path excluded",
			code: "fn run() {\n    test::black_box(1);\n}\n",
			line: "test::black_box",
		},
		{
			name: "std use excluded",
			code: "use std::collections::HashMap;\n\nfn run() {\n    HashMap::new();\n}\n",
			line: "HashMap::new",
		},
		{
			name: "crate path excluded",
			code: "fn run() {\n    crate::foo::bar();\n}\n",
			line: "crate::foo::bar",
		},
		{
			name: "self path excluded",
			code: "fn run() {\n    self::bar();\n}\n",
			line: "self::bar",
		},
		{
			name: "super path excluded",
			code: "fn run() {\n    super::bar();\n}\n",
			line: "super::bar",
		},
		{
			name: "use crate path excluded",
			code: "use crate::foo::bar;\n\nfn run() {\n    bar();\n}\n",
			line: "bar()",
		},
		{
			name: "macro invocation excluded",
			code: "use tokio::info;\n\nfn run() {\n    info!(\"hi\");\n}\n",
			line: "info!",
		},
		{
			name: "qualified macro invocation excluded",
			code: "fn run() {\n    tokio::info!(\"hi\");\n}\n",
			line: "tokio::info!",
		},
		{
			name: "method call excluded",
			code: "use serde_json::from_str;\n\nfn run(x: S) {\n    x.from_str();\n}\n",
			line: "x.from_str",
		},
		{
			name: "generic method call excluded",
			code: "fn run(x: S) {\n    x.collect::<Vec<_>>();\n}\n",
			line: "x.collect",
		},
		{
			name: "chained method on associated fn returns only associated fn",
			code: "use tokio::sync::Mutex;\n\nfn run() {\n    Mutex::new(1).lock();\n}\n",
			line: "Mutex::new(1).lock()",
			want: []string{`src/run.rs:4 rust Mutex::new "tokio" method=false type=Mutex`},
		},
		{
			name: "prelude trait method Default::default excluded",
			code: "fn run() {\n    Default::default();\n}\n",
			line: "Default::default",
		},
		{
			name: "qualified trait call excluded",
			code: "use tokio::sync::Mutex;\n\nfn run() {\n    <Mutex as Default>::default();\n}\n",
			line: "default()",
		},
		{
			name: "trait method via type path Value::from excluded",
			code: "use serde_json::Value;\n\nfn run() {\n    Value::from(1);\n}\n",
			line: "Value::from",
		},
		{
			name: "trait method via type path Value::default excluded",
			code: "use serde_json::Value;\n\nfn run() {\n    Value::default();\n}\n",
			line: "Value::default",
		},
		{
			name: "extern crate alias resolves to crates.io crate",
			code: "extern crate serde_json as sj;\n\nfn run() {\n    sj::from_str(\"a\");\n}\n",
			line: "sj::from_str",
			want: []string{`src/run.rs:4 rust sj::from_str "serde_json" method=false`},
		},
		{
			name: "extern crate without alias resolves to crates.io crate",
			code: "#[macro_use]\nextern crate serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:5 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "use through extern crate alias resolves to crates.io crate",
			code: "extern crate serde_json as sj;\nuse sj::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{`src/run.rs:5 rust from_str "serde_json" method=false`},
		},
		{
			name: "extern crate underscore alias does not shadow crate",
			code: "extern crate serde_json as _;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{`src/run.rs:4 rust serde_json::from_str "serde_json" method=false`},
		},
		{
			name: "extern crate self alias shadows crate name",
			code: "extern crate self as serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "extern crate in edition 2015 stays unknown",
			extra: fakeRepo{
				"Cargo.toml": "[package]\nname = \"old\"\nedition = \"2015\"\n\n[dependencies]\nserde_json = \"1.0\"\n",
			},
			code: "extern crate serde_json as sj;\n\nfn run() {\n    sj::from_str(\"a\");\n}\n",
			line: "sj::from_str",
		},
		{
			name: "path dependency excluded",
			code: "fn run() {\n    local_dep::run();\n}\n",
			line: "local_dep::run",
		},
		{
			name: "git dependency excluded",
			code: "fn run() {\n    git_dep::run();\n}\n",
			line: "git_dep::run",
		},
		{
			name: "registry dependency excluded",
			code: "fn run() {\n    reg_dep::run();\n}\n",
			line: "reg_dep::run",
		},
		{
			name: "path dependency with a version excluded",
			code: "fn run() {\n    member::run();\n}\n",
			line: "member::run",
		},
		{
			name: "renamed dependency reports Cargo.toml package name",
			code: "fn run() {\n    my_yaml::from_str(\"a\");\n}\n",
			line: "my_yaml::from_str",
			want: []string{`src/run.rs:2 rust my_yaml::from_str "serde-yaml" method=false`},
		},
		{
			name: "hyphenated dependency reports Cargo.toml crate name",
			code: "fn run() {\n    serde_yaml::from_str(\"a\");\n}\n",
			line: "serde_yaml::from_str",
			want: []string{`src/run.rs:2 rust serde_yaml::from_str "serde-yaml" method=false`},
		},
		{
			name: "workspace inherited dependency in member crate",
			path: "crates/app/src/main.rs",
			code: "fn run() {\n    ws_util::do_work();\n}\n",
			line: "ws_util::do_work",
			want: []string{`crates/app/src/main.rs:2 rust ws_util::do_work "real-ws-util" method=false`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := tt.path
			if p == "" {
				p = "src/run.rs"
			}
			repo := fakeRepo{
				"Cargo.toml":               baseCargo,
				"crates/member/Cargo.toml": memberCargo,
				"crates/app/Cargo.toml":    appCargo,
				p:                          tt.code,
			}
			maps.Copy(repo, tt.extra)

			got := libraryCalls(t, repo, p, tt.line)

			assert.Equal(t, tt.want, got)
		})
	}
}

// A module of the build script sees the build-dependencies, as the script
// does; one that may be the build script's or another target's is unknown.
func TestLibraryCalls_RustBuildScriptModules(t *testing.T) {
	const (
		cargo = "[package]\nname = \"app\"\nedition = \"2021\"\n\n" +
			"[dependencies]\ngen = { package = \"app-gen\", version = \"1\" }\n\n" +
			"[build-dependencies]\ngen = { package = \"build-gen\", version = \"1\" }\n"
		app   = "app-gen"
		build = "build-gen"
	)

	tests := []struct {
		name  string
		path  string
		files fakeRepo
		want  string // the crate gen names, "" when unknown
	}{
		{
			name:  "a module of the build script",
			path:  "helper.rs",
			files: fakeRepo{"build.rs": "mod helper;\n\nfn main() {}\n"},
			want:  build,
		},
		{
			name: "a nested module of a build script elsewhere",
			path: "build/helper/deep.rs",
			files: fakeRepo{
				"Cargo.toml":          strings.Replace(cargo, "edition", "build = \"build/main.rs\"\nedition", 1),
				"build/main.rs":       "mod helper;\n\nfn main() {}\n",
				"build/helper/mod.rs": "pub mod deep;\n",
			},
			want: build,
		},
		{
			name:  "a module of the library",
			path:  "src/helper.rs",
			files: fakeRepo{"build.rs": "mod other;\n\nfn main() {}\n", "other.rs": "", "src/lib.rs": "mod helper;\n"},
			want:  app,
		},
		{
			name:  "a test's shared module, with a build script whose modules are read",
			path:  "tests/common/mod.rs",
			files: fakeRepo{"build.rs": "mod other;\n\nfn main() {}\n", "other.rs": "", "tests/it.rs": "mod common;\n"},
			want:  app,
		},
		{
			name:  "no build script",
			path:  "helper.rs",
			files: fakeRepo{},
			want:  app,
		},
		{
			name: "a module of the build script and of the library",
			path: "src/helper.rs",
			files: fakeRepo{
				"Cargo.toml":   strings.Replace(cargo, "edition", "build = \"src/build.rs\"\nedition", 1),
				"src/build.rs": "mod helper;\n\nfn main() {}\n",
				"src/lib.rs":   "mod helper;\n",
			},
		},
		{
			name:  "a build script module at a #[path]",
			path:  "tools/helper.rs",
			files: fakeRepo{"build.rs": "#[path = \"tools/helper.rs\"]\nmod helper;\n\nfn main() {}\n"},
			want:  build,
		},
		{
			name: "a module beside a file a #[path] names",
			path: "tools/deep.rs",
			files: fakeRepo{
				"build.rs":     "#[path = \"tools/gen.rs\"]\nmod gen_tool;\n\nfn main() {}\n",
				"tools/gen.rs": "mod deep;\n",
			},
			want: build,
		},
		{
			name: "a #[path] in a module file that isn't mod.rs",
			path: "deep.rs",
			files: fakeRepo{
				"build.rs":  "mod helper;\n\nfn main() {}\n",
				"helper.rs": "#[path = \"deep.rs\"]\nmod other;\n",
			},
			want: build,
		},
		{
			name:  "a build script module at a #[path], also the library's",
			path:  "src/helper.rs",
			files: fakeRepo{"build.rs": "#[path = \"src/helper.rs\"]\nmod helper;\n\nfn main() {}\n", "src/lib.rs": "mod helper;\n"},
		},
		{
			name:  "a module of the library, beside a build script module at another #[path]",
			path:  "src/helper.rs",
			files: fakeRepo{"build.rs": "#[path = \"tools/gen.rs\"]\nmod gen_tool;\n\nfn main() {}\n", "src/lib.rs": "mod helper;\n"},
			want:  app,
		},
		{
			name:  "a module of the library, beside a build script module Bark can't follow",
			path:  "src/helper.rs",
			files: fakeRepo{"build.rs": "#[cfg_attr(unix, path = \"src/helper.rs\")]\nmod helper;\n\nfn main() {}\n", "src/lib.rs": "mod helper;\n"},
		},
		{
			name:  "a module the build script declares per platform",
			path:  "tools/unix.rs",
			files: fakeRepo{"build.rs": "#[cfg(unix)]\n#[path = \"tools/unix.rs\"]\nmod imp;\n#[cfg(windows)]\n#[path = \"tools/windows.rs\"]\nmod imp;\n\nfn main() {}\n"},
			want:  build,
		},
		{
			name:  "a module in an inline module of the build script",
			path:  "support/helper.rs",
			files: fakeRepo{"build.rs": "mod support {\n    mod helper;\n}\n\nfn main() {}\n"},
			want:  build,
		},
		{
			name:  "a #[path] in an inline module of the build script",
			path:  "support/tools/helper.rs",
			files: fakeRepo{"build.rs": "mod support {\n    #[path = \"tools/helper.rs\"]\n    mod helper;\n}\n\nfn main() {}\n"},
			want:  build,
		},
		{
			name:  "a module of the build script and of an integration test",
			path:  "tests/common/mod.rs",
			files: fakeRepo{"build.rs": "mod tests;\n\nfn main() {}\n", "tests.rs": "mod common;\n", "tests/it.rs": "mod common;\n"},
		},
		{
			name:  "a build script module both files could be",
			path:  "helper.rs",
			files: fakeRepo{"build.rs": "mod helper;\n\nfn main() {}\n", "helper/mod.rs": ""},
		},
		{
			name:  "a build script module both files could be, one of them unreadable",
			path:  "helper.rs",
			files: fakeRepo{"build.rs": "mod helper;\n\nfn main() {}\n", "helper/mod.rs": "\x00"},
		},
		{
			name:  "a build script module named mod",
			path:  "mod/mod.rs",
			files: fakeRepo{"build.rs": "mod r#mod;\n\nfn main() {}\n"},
			want:  build,
		},
		{
			name:  "a module in a build script module named mod",
			path:  "mod/child.rs",
			files: fakeRepo{"build.rs": "mod r#mod;\n\nfn main() {}\n", "mod.rs": "mod child;\n"},
			want:  build,
		},
		{
			name: "a module of the library, beside a build script module outside the repository",
			path: "src/helper.rs",
			files: fakeRepo{
				"build.rs":            "#[path = \"../shared/helper.rs\"]\nmod shared;\n\nfn main() {}\n",
				"../shared/helper.rs": "#[cfg_attr(unix, path = \"unix.rs\")]\nmod imp;\n",
				"src/lib.rs":          "mod helper;\n",
			},
			want: app,
		},
		{
			name: "a module of a build script that is also a binary",
			path: "helper.rs",
			files: fakeRepo{
				"Cargo.toml": strings.Replace(cargo, "edition", "build = \"shared.rs\"\nedition", 1) + "\n[[bin]]\nname = \"app\"\npath = \"shared.rs\"\n",
				"shared.rs":  "mod helper;\n\nfn main() {}\n",
			},
		},
		{
			name:  "no target found, and a build script Bark can't read",
			path:  "helper.rs",
			files: fakeRepo{"build.rs": "mod helper;\x00\n"},
		},
		{
			name:  "a file named like the build script in a module of it",
			path:  "helper/build.rs",
			files: fakeRepo{"build.rs": "mod helper;\n", "helper.rs": "mod build;\n"},
			want:  build,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml": cargo,
				tt.path:      "fn run() {\n    gen::run();\n}\n",
			}
			maps.Copy(repo, tt.files)

			var want []string
			if tt.want != "" {
				want = []string{fmt.Sprintf("%s:2 rust gen::run %q method=false", tt.path, tt.want)}
			}

			assert.Equal(t, want, libraryCalls(t, repo, tt.path, "gen::run"))
		})
	}
}

func TestRustGlobMayProvide_NotExponentialInRepeatedSuperGlobs(t *testing.T) {
	const cargo = `[package]
name = "app"
edition = "2021"

[dependencies]
serde_json = "1.0"
`
	const depth = 24
	var b strings.Builder
	for i := range depth {
		fmt.Fprintf(&b, "mod m%d {\nuse super::*;\nuse super::{*};\n", i)
	}
	b.WriteString("fn t() {\nserde_json::from_str(\"a\");\n}\n")
	for range depth {
		b.WriteString("}\n")
	}

	repo := fakeRepo{
		"Cargo.toml": cargo,
		"src/run.rs": b.String(),
	}

	got := libraryCalls(t, repo, "src/run.rs", "serde_json::from_str")

	assert.Equal(t, []string{`src/run.rs:74 rust serde_json::from_str "serde_json" method=false`}, got)
}
