package enclosing

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func libraryCalls(t *testing.T, repo fakeRepo, p, line string) []string {
	t.Helper()
	n := lineOf(t, repo[p], line)
	var out []string
	for _, c := range LibraryCalls(t.Context(), addDiff(repo, p, n, n), repo) {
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
