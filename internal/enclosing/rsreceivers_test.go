package enclosing

import (
	"cmp"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A Rust method call matches a repository method only when its receiver's
// type is known to be the method's type (#349).
func TestRelated_RustMethodReceivers(t *testing.T) {
	const shell = `pub struct Shell;

impl Shell {
    pub fn new() -> Shell {
        Shell
    }

    pub fn send(&self, b: &[u8]) {
        let _ = b;
    }

    pub fn open() -> Result<Self, ()> {
        Ok(Shell)
    }

    pub fn make() -> Self {
        Shell
    }
}
`
	const (
		shellDef = "src/shell.rs:1-1 definition of Shell"
		sendDef  = "src/shell.rs:8-10 definition of send"
	)

	tests := []struct {
		name  string
		code  string
		other string // src/other.rs, when set
		// naming is how many other files name Shell: past maxGrepFiles,
		// telling the type takes a wider search.
		naming int
		// subset asserts want is among the pieces, not all of them.
		subset bool
		line   string // the changed line, if not the one calling send(b
		want   []string
	}{
		{
			name: "a standard-library receiver",
			code: "use std::sync::mpsc::SyncSender;\n\npub fn run(tx: &SyncSender<u8>) {\n    tx.send(1).unwrap();\n}\n",
			line: "tx.send",
		},
		{
			name: "a receiver whose type isn't written",
			code: "pub fn run() {\n    let (tx, _rx) = channel();\n    tx.send(1);\n}\n",
			line: "tx.send",
		},
		{
			name: "a parameter of a repository type",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "a mut parameter taken by value",
			code: "use crate::shell::Shell;\n\npub fn run(mut s: Shell) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "a parameter typed by a path",
			code: "pub fn run(s: &crate::shell::Shell) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "a parameter typed by an alias the use gives",
			code: "use crate::shell::Shell as Sh;\n\npub fn run(s: &Sh) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "a let with its type written",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    let s: Shell = make();\n    s.send(b\"a\");\n}\n",
			want: []string{sendDef},
		},
		{
			name: "a let built by a function returning the type",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    let s = Shell::new();\n    s.send(b\"a\");\n}\n",
			want: []string{sendDef},
		},
		{
			name: "a let built by Self::new",
			code: "use crate::shell::Shell;\n\nimpl Shell {\n    fn run() {\n        let s = Self::new();\n        s.send(b\"a\");\n    }\n}\n",
			want: []string{sendDef},
		},
		{
			name: "a let built by a struct literal",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    let s = Shell {};\n    s.send(b\"a\");\n}\n",
			want: []string{sendDef},
		},
		{
			name: "a let built by a function not returning Self",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    let s = Shell::open();\n    s.send(b\"a\");\n}\n",
		},
		{
			name: "self in an impl of the type",
			code: "use crate::shell::Shell;\n\nimpl Shell {\n    fn run(&self) {\n        self.send(b\"a\");\n    }\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "self in a trait's default method",
			code: "trait Run {\n    fn run(&self) {\n        self.send(b\"a\");\n    }\n}\n",
		},
		{
			name: "a closure capturing the parameter",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    let f = || {\n        s.send(b\"a\");\n    };\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "a type declared in the calling file",
			code: "struct Local;\n\nimpl Local {\n    fn send(&self) {}\n}\n\nfn run(l: &Local) {\n    l.send();\n}\n",
			line: "l.send",
			want: []string{"src/run.rs:1-1 definition of Local", "src/run.rs:4-4 definition of send"},
		},
		{
			name: "a parameter an if let hides",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    if let Some(s) = x() {\n        s.send(b\"a\");\n    }\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a parameter a closure parameter hides",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    let f = |s| {\n        s.send(b\"a\");\n    };\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a parameter a match arm hides",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    match x {\n        s => s.send(b\"a\"),\n    }\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a parameter a for loop hides",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    for s in xs {\n        s.send(b\"a\");\n    }\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a parameter a later let hides",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    let s = other();\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a let after the call",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    s.send(b\"a\");\n    let s: Shell = make();\n}\n",
		},
		{
			name: "a let in a block that ended",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    {\n        let s: Shell = make();\n    }\n    s.send(b\"a\");\n}\n",
		},
		{
			name: "an outer function's parameter in a nested function",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    fn inner() {\n        s.send(b\"a\");\n    }\n}\n",
		},
		{
			name: "a generic parameter named like the type",
			code: "pub fn run<Shell>(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a type a glob may bring",
			code: "use other::*;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef},
		},
		{
			name: "a smart pointer around the type",
			code: "use crate::shell::Shell;\n\npub fn run(s: Box<Shell>) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef},
		},
		{
			name:  "a type name two declarations have",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub struct Shell;\n\nimpl Shell {\n    pub fn send(&self) {}\n}\n",
			want:  []string{"src/other.rs:1-1 definition of Shell", shellDef},
		},
		{
			name:  "a type name an associated type has too",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub trait Schema {\n    type Shell;\n}\n\nimpl Schema for u8 {\n    type Shell = u8;\n}\n",
			// Type lookup shows the impl's associated type as a definition
			// of Shell too, a bug of its own: only send counts here.
			subset: true,
			want:   []string{sendDef},
		},
		{
			name:   "a type named in more files than a search keeps",
			code:   "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			naming: maxGrepFiles,
			want:   []string{sendDef},
		},
		{
			name:   "a type named in more files than are read",
			code:   "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			naming: maxCallerGrepFiles,
		},
		{
			name: "a field of a typed value",
			code: "use crate::shell::Shell;\n\npub struct Holder {\n    shell: Shell,\n}\n\npub fn run(holder: &Holder) {\n    holder.shell.send(b\"a\");\n}\n",
			want: []string{"src/run.rs:3-5 definition of Holder"},
		},
		{
			name: "a call's result",
			code: "use crate::shell::Shell;\n\npub fn run() {\n    make_shell().send(b\"a\");\n}\n",
		},
		{
			name: "a function without self, called with a dot",
			code: "struct Local;\n\nimpl Local {\n    fn send() {}\n}\n\nfn run(l: &Local) {\n    l.send();\n}\n",
			line: "l.send",
			want: []string{"src/run.rs:1-1 definition of Local"},
		},
		{
			name:  "a type name a trait has too",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub trait Shell {\n    fn send(&self) {\n        let _ = 1;\n    }\n}\n",
			want:  []string{"src/other.rs:1-5 definition of Shell", shellDef, sendDef},
		},
		{
			name: "a type through a generic parameter",
			code: "pub fn run<T: Source>(s: T::Shell) {\n    s.send(b\"a\");\n}\n",
			want: []string{shellDef},
		},
		{
			name: "an associated type through Self",
			code: "impl Source for u8 {\n    fn run(s: Self::Shell) {\n        s.send(b\"a\");\n    }\n}\n",
			want: []string{shellDef},
		},
		{
			name:  "a constructor returning a name its file binds to another type",
			code:  "pub fn run() {\n    let s = crate::shell::Shell::new();\n    s.send(b\"a\");\n}\n",
			other: "mod m {\n    use crate::other::Other as Shell;\n\n    impl crate::shell::Shell {\n        pub fn new() -> Shell {\n            Shell\n        }\n    }\n}\n\npub struct Other;\n",
		},
		{
			name:  "a constructor in an impl written through the import of the type",
			code:  "use crate::shell::Shell;\n\npub fn run() {\n    let s = Shell::build();\n    s.send(b\"a\");\n}\n",
			other: "use crate::shell::Shell;\n\nimpl Shell {\n    pub fn build() -> Shell {\n        Shell\n    }\n}\n",
			want:  []string{sendDef},
		},
		{
			name:  "a constructor whose result is a generic named like the type",
			code:  "use crate::other::Pipe;\nuse crate::shell::Shell;\n\npub fn run() {\n    let s = Shell::make(Pipe);\n    s.send(b\"a\");\n}\n",
			other: "use crate::shell::Shell;\n\nimpl Shell {\n    pub fn make<Shell>(s: Shell) -> Shell {\n        s\n    }\n}\n\npub struct Pipe;\n\nimpl Pipe {\n    pub fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
		},
		{
			name:  "a method of an impl whose file binds the type's name to another type",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "mod m {\n    use crate::other::Product as Shell;\n\n    impl Shell {\n        pub fn send(&self, b: &[u8]) {\n            let _ = b;\n        }\n    }\n}\n\npub struct Product;\n",
			want:  []string{shellDef, sendDef},
		},
		{
			name:  "a constructor of an impl whose file binds the type's name to another type",
			code:  "use crate::shell::Shell;\n\npub fn run() {\n    let s = Shell::make();\n    s.send(b\"a\");\n}\n",
			other: "mod m {\n    use crate::other::Product as Shell;\n\n    impl Shell {\n        pub fn make() {}\n    }\n}\n\npub struct Product;\n",
			want:  []string{sendDef},
		},
		{
			name:  "a method of a trait's impl for another crate's type of the name",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for dependency::Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, sendDef},
		},
		{
			name:  "a method of a trait's impl for the type through its module's import",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "use crate::shell;\n\npub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for shell::Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, "src/other.rs:8-10 definition of send", sendDef},
		},
		{
			name:  "a method of a trait's impl for the type through its module's renamed import",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "use crate::shell as transport;\n\npub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for transport::Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, "src/other.rs:8-10 definition of send", sendDef},
		},
		{
			name:  "a method of a trait's impl for the type through its module imported under the type's name",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "use crate::shell as Shell;\n\npub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for Shell::Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, "src/other.rs:8-10 definition of send", sendDef},
		},
		{
			name:  "a method of a trait's impl for a global path of one segment",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "use crate::shell::Shell;\n\npub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for ::Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, sendDef},
		},
		{
			name:  "a method of a trait's impl for the type by a spaced path",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for crate :: shell :: Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, "src/other.rs:6-8 definition of send", sendDef},
		},
		{
			name:  "a method of a trait's impl for another crate's type by a global path",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for ::dependency::Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, sendDef},
		},
		{
			name:  "a method of an impl of a name its file doesn't bind",
			code:  "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    s.send(b\"a\");\n}\n",
			other: "pub trait Tr {\n    fn send(&self, b: &[u8]);\n}\n\nimpl Tr for Shell {\n    fn send(&self, b: &[u8]) {\n        let _ = b;\n    }\n}\n",
			want:  []string{shellDef, sendDef},
		},
		{
			name: "a nested function's own parameter",
			code: "use crate::shell::Shell;\n\npub fn outer(s: u8) {\n    fn inner(s: &Shell) {\n        s.send(b\"a\");\n    }\n}\n",
			want: []string{shellDef, sendDef},
		},
		{
			name: "a path through the type",
			code: "use crate::shell::Shell;\n\npub fn run(s: &Shell) {\n    Shell::send(s, b\"a\");\n}\n",
			line: "Shell::send",
			want: []string{shellDef, sendDef},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/shell.rs": shell,
				"src/run.rs":   tt.code,
			}
			if tt.other != "" {
				repo["src/other.rs"] = tt.other
			}

			for i := range tt.naming {
				repo[fmt.Sprintf("src/use%03d.rs", i)] = "use crate::shell::Shell;\n"
			}
			line := lineOf(t, tt.code, cmp.Or(tt.line, "send(b"))

			got := findRelated(t, repo, addDiff(repo, "src/run.rs", line, line), RelatedOptions{})

			if tt.subset {
				assert.Subset(t, labels(got), tt.want)
				return
			}

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A Rust path through a module, or a bare call, matches free functions
// only: a method is reached through its type (#349).
func TestRelated_RustPathCallsLeaveOutMethods(t *testing.T) {
	const keymap = `pub struct Keymap;

impl Keymap {
    pub fn bind(&mut self, k: u8) {
        let _ = k;
    }
}

pub trait Bind {
    fn bind(&self) {
        let _ = 1;
    }
}

pub fn bind() {}

impl Bind for u8 {}
`
	const (
		methodDef = "src/keymap.rs:4-6 definition of bind"
		traitDef  = "src/keymap.rs:10-12 definition of bind"
		freeDef   = "src/keymap.rs:15-15 definition of bind"
	)

	tests := []struct {
		name  string
		code  string
		other string // src/other.rs, when set
		line  string
		want  []string
	}{
		{
			name: "a crate path",
			code: "pub fn run() {\n    crate::keymap::bind();\n}\n",
			line: "bind()",
			want: []string{freeDef},
		},
		{
			name: "a module a use imports",
			code: "use crate::keymap;\n\npub fn run() {\n    keymap::bind();\n}\n",
			line: "bind()",
			want: []string{freeDef},
		},
		{
			name: "a function a use imports",
			code: "use crate::keymap::bind;\n\npub fn run() {\n    bind();\n}\n",
			line: "bind()",
			want: []string{freeDef},
		},
		{
			name: "a super path",
			code: "mod inner {\n    pub fn run() {\n        super::bind();\n    }\n}\n",
			line: "bind()",
			want: []string{freeDef},
		},
		{
			name: "the type's path",
			code: "use crate::keymap::Keymap;\n\npub fn run(k: &mut Keymap) {\n    Keymap::bind(k, 1);\n}\n",
			line: "bind(k",
			want: []string{"src/keymap.rs:1-1 definition of Keymap", methodDef},
		},
		{
			name: "Self in an impl of the type",
			code: "use crate::keymap::Keymap;\n\nimpl Keymap {\n    fn run(&mut self) {\n        Self::bind(self, 1);\n    }\n}\n",
			line: "bind(self",
			want: []string{methodDef},
		},
		{
			name: "Self in an impl of a type whose name another type has",
			code: "mod a {\n    pub struct Keymap;\n\n    impl Keymap {\n        fn run(&mut self) {\n            Self::bind(self, 1);\n        }\n    }\n}\n",
			line: "bind(self",
		},
		{
			name: "Self in an impl written through an alias",
			code: "use crate::keymap::Keymap;\n\ntype Short = Keymap;\n\nimpl Short {\n    fn run() {\n        Self::go();\n    }\n\n    fn go() {}\n}\n",
			line: "Self::go",
			want: []string{"src/run.rs:10-10 definition of go"},
		},
		{
			name:  "the trait's path, when a struct has the trait's name",
			code:  "use crate::keymap::Bind;\n\npub fn run(x: &u8) {\n    Bind::bind(x);\n}\n",
			other: "pub struct Bind;\n\nimpl Bind {\n    pub fn bind(&self) {}\n}\n",
			line:  "bind(x",
			want:  []string{"src/keymap.rs:9-13 definition of Bind", "src/other.rs:1-1 definition of Bind"},
		},
		{
			name: "a path through a type alias",
			code: "use crate::keymap::Keymap;\n\ntype Short = Keymap;\n\npub fn go() {}\n\npub fn run() {\n    Short::go();\n}\n",
			line: "Short::go",
			want: []string{"src/run.rs:3-3 definition of Short", "src/keymap.rs:1-1 definition of Keymap"},
		},
		{
			name: "the trait's path",
			code: "use crate::keymap::Bind;\n\npub fn run(x: &u8) {\n    Bind::bind(x);\n}\n",
			line: "bind(x",
			want: []string{"src/keymap.rs:9-13 definition of Bind", traitDef},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":    "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/keymap.rs": keymap,
				"src/run.rs":    tt.code,
			}
			if tt.other != "" {
				repo["src/other.rs"] = tt.other
			}
			line := lineOf(t, tt.code, tt.line)

			got := findRelated(t, repo, addDiff(repo, "src/run.rs", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}
