package enclosing

import (
	"cmp"
	"fmt"
	"maps"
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
			want:  []string{shellDef, sendDef},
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
			name: "a field of a typed value (#363)",
			code: "use crate::shell::Shell;\n\npub struct Holder {\n    shell: Shell,\n}\n\npub fn run(holder: &Holder) {\n    holder.shell.send(b\"a\");\n}\n",
			want: []string{"src/run.rs:3-5 definition of Holder", sendDef},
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
		},
		{
			name: "an associated type through Self",
			code: "impl Source for u8 {\n    fn run(s: Self::Shell) {\n        s.send(b\"a\");\n    }\n}\n",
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
			name:  "a bare call beside a blanket impl",
			code:  "use crate::keymap::bind;\n\npub fn run() {\n    bind();\n}\n",
			other: "impl<T> Bind for T {\n    fn bind(&self) {}\n}\n",
			line:  "bind()",
			want:  []string{freeDef},
		},
		{
			name:  "a bare call beside an impl for a primitive",
			code:  "use crate::keymap::bind;\n\npub fn run() {\n    bind();\n}\n",
			other: "impl Bind for u16 {\n    fn bind(&self) {}\n}\n",
			line:  "bind()",
			want:  []string{freeDef},
		},
		{
			name: "a function nested in a method",
			code: "impl Bind for Keymap {\n    fn bind(&self) {\n        fn helper() {}\n        helper();\n    }\n}\n",
			line: "        helper();",
			want: []string{"src/run.rs:3-3 definition of helper"},
		},
		{
			name: "a function of a sibling block",
			code: "pub fn run(a: bool) {\n    if a {\n        fn helper() {}\n        helper();\n    } else {\n        fn helper() {}\n        helper(); // second\n    }\n}\n",
			line: "// second",
			want: []string{"src/run.rs:6-6 definition of helper"},
		},
		{
			name: "a nested function hiding an outer block's and the module's",
			code: "fn helper() {}\n\npub fn run() {\n    fn helper() {}\n    {\n        helper(); // call\n        fn helper() {}\n    }\n}\n",
			line: "// call",
			want: []string{"src/run.rs:7-7 definition of helper"},
		},
		{
			name: "a bare call beside a module nested in the function",
			code: "fn helper() {}\n\npub fn run() {\n    mod inner {\n        pub fn helper() {}\n    }\n    helper();\n}\n",
			line: "    helper();",
			want: []string{"src/run.rs:1-1 definition of helper"},
		},
		{
			name: "a bare call in a module nested in the function",
			code: "pub fn run() {\n    fn helper() {}\n    mod inner {\n        fn helper() {}\n        fn call() {\n            helper();\n        }\n    }\n}\n",
			line: "            helper();",
			want: []string{"src/run.rs:4-4 definition of helper"},
		},
		{
			name: "a bare call beside a module in an inner block",
			code: "pub fn run() {\n    fn helper() {}\n    {\n        mod inner {\n            pub fn helper() {}\n        }\n        helper();\n    }\n}\n",
			line: "        helper();",
			want: []string{"src/run.rs:2-2 definition of helper"},
		},
		{
			name: "a crate path beside a nested function",
			code: "pub fn run() {\n    fn bind() {}\n    crate::bind();\n}\n",
			line: "crate::bind",
			want: []string{freeDef},
		},
		{
			name: "a variable hiding a nested function and the module's",
			code: "fn helper() {}\n\npub fn run() {\n    fn helper() {}\n    let helper = || {};\n    helper(); // call\n}\n",
			line: "// call",
		},
		{
			name:  "a use hiding a nested function and the module's",
			code:  "fn helper() {}\n\npub fn run() {\n    fn helper() {}\n    {\n        use crate::other::helper;\n        helper(); // call\n    }\n}\n",
			other: "pub fn helper() {}\n",
			line:  "// call",
		},
		{
			name: "beside a module without a name",
			code: "mod _ {}\n\nfn helper() {}\n\npub fn run() {\n    helper(); // call\n}\n",
			line: "// call",
			want: []string{"src/run.rs:3-3 definition of helper"},
		},
		{
			name: "a parameter hiding the module's function",
			code: "fn helper() {}\n\npub fn run(helper: fn()) {\n    helper(); // call\n}\n",
			line: "// call",
		},
		{
			name: "a tuple struct of the function",
			code: "pub fn run() {\n    struct Point(u8);\n    Point(1); // call\n}\n",
			line: "// call",
			want: []string{"src/run.rs:2-2 definition of Point"},
		},
		{
			name: "a nested module's path beside the module's function",
			code: "fn helper() {}\n\npub fn run() {\n    mod inner {\n        pub fn helper() {}\n    }\n    inner::helper();\n}\n",
			line: "inner::helper",
			want: []string{"src/run.rs:5-5 definition of helper"},
		},
		{
			name: "a nested function with a variant per platform",
			code: "pub fn run() {\n    #[cfg(unix)]\n    fn helper() {}\n    #[cfg(windows)]\n    fn helper() {}\n    helper();\n}\n",
			line: "    helper();",
			want: []string{"src/run.rs:3-3 definition of helper", "src/run.rs:5-5 definition of helper"},
		},
		{
			name:  "a method of an impl nested in a function",
			code:  "use crate::keymap::Keymap;\n\npub fn run() {\n    Keymap::reset();\n}\n",
			other: "fn setup() {\n    impl crate::keymap::Keymap {\n        fn reset() {}\n    }\n}\n",
			line:  "reset()",
			want:  []string{"src/keymap.rs:1-1 definition of Keymap", "src/other.rs:3-3 definition of reset"},
		},
		{
			name:  "a function nested in another function",
			code:  "pub fn run() {\n    helper();\n}\n",
			other: "impl Keymap {\n    fn free(&self) {\n        fn helper() {}\n    }\n}\n\nfn outer() {\n    fn helper() {}\n}\n",
			line:  "helper()",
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

// A Rust method call on a field (x.f, x.f.g) is typed by the declared type
// of each field, read in the struct's own file (#363).
func TestRelated_RustFieldReceivers(t *testing.T) {
	const tools = `pub struct Tools;

impl Tools {
    pub fn pending_ids(&self) -> Vec<u32> {
        Vec::new()
    }
}
`
	const (
		idsDef = "src/tools.rs:4-6 definition of pending_ids"
		use    = "use crate::tools::Tools;\n\n"
		call   = "pending_ids"
	)

	var (
		found = []string{idsDef}
		// none is for a receiver of unknown type: no method is shown.
		none []string
	)

	tests := []struct {
		name string
		code string // src/run.rs
		// files are the other files of the repository.
		files map[string]string
		// line is the changed line, if not the one calling pending_ids.
		line string
		want []string
	}{
		{
			name: "the issue's example, across two files",
			code: use + "pub struct Ctx {\n    tools: Tools,\n}\n\npub struct Runner {\n    ctx: Ctx,\n}\n\nimpl Runner {\n    pub fn finish(&self) {\n        let ids = self.ctx.tools.pending_ids();\n    }\n}\n",
			want: found,
		},
		{
			name: "a field of a typed parameter",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field of a let with its type written",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run(x: u8) {\n    let env: Env = make(x);\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field of a parameter a closure captures",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    let f = || {\n        env.handle.pending_ids();\n    };\n}\n",
			want: found,
		},
		{
			name: "a field of a closure parameter with its type written",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run() {\n    let f = |env: &Env| {\n        env.handle.pending_ids();\n    };\n}\n",
			want: found,
		},
		{
			name: "a field typed by a reference with a lifetime",
			code: use + "pub struct Env<'a> {\n    handle: &'a Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field typed by a mutable reference",
			code: use + "pub struct Env<'a> {\n    handle: &'a mut Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field typed by a path",
			code: "pub struct Env {\n    handle: crate::tools::Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field whose type the struct's file imports and the caller's doesn't",
			code: "use crate::env::Env;\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			files: map[string]string{
				"src/env.rs": use + "pub struct Env {\n    pub handle: Tools,\n}\n",
			},
			want: found,
		},
		{
			name: "a field typed Self",
			line: "self.prev.id",
			code: "pub struct Node {\n    prev: &'static Self,\n}\n\nimpl Node {\n    fn id(&self) -> u8 {\n        1\n    }\n\n    fn walk(&self) -> u8 {\n        self.prev.id()\n    }\n}\n",
			want: []string{"src/run.rs:6-8 definition of id"},
		},
		{
			name: "a field typed by a generic parameter",
			code: use + "pub struct Env<T> {\n    handle: T,\n}\n\npub fn run(env: &Env<Tools>) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by an Arc",
			code: use + "use std::sync::Arc;\n\npub struct Env {\n    handle: Arc<Tools>,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by a Box",
			code: use + "pub struct Env {\n    handle: Box<Tools>,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by an alias",
			code: use + "type Handle = Tools;\n\npub struct Env {\n    handle: Handle,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by an outside crate's type",
			code: "use other::Tools;\n\npub struct Env {\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			files: map[string]string{
				"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nother = \"1\"\n",
			},
			want: none,
		},
		{
			name: "a field typed by a tuple",
			code: use + "pub struct Env {\n    handle: (Tools, u8),\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by a slice reference",
			code: use + "pub struct Env<'a> {\n    handle: &'a [Tools],\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by a trait object",
			code: use + "pub trait Handle {\n    fn pending_ids(&self) -> Vec<u32>;\n}\n\npub struct Env<'a> {\n    handle: &'a dyn Handle,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field typed by a dereferencing trait object",
			code: use + "use std::ops::Deref;\n\npub struct Env<'a> {\n    handle: &'a dyn Deref<Target = Tools>,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a tuple struct's field read by index",
			code: use + "pub struct Env(Tools);\n\npub fn run(env: &Env) {\n    env.0.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field the struct doesn't declare",
			code: use + "pub struct Env {\n    other: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field of a struct declared twice",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			files: map[string]string{
				"src/other.rs": use + "pub struct Env {\n    handle: Tools,\n}\n",
			},
			want: none,
		},
		{
			name: "a field of a struct declared twice under cfg",
			code: use + "#[cfg(unix)]\npub struct Env {\n    handle: Tools,\n}\n\n#[cfg(not(unix))]\npub struct Env {\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field declared twice under cfg",
			code: use + "pub struct Env {\n    #[cfg(unix)]\n    handle: Tools,\n    #[cfg(not(unix))]\n    handle: u8,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field under cfg",
			code: use + "pub struct Env {\n    #[cfg(unix)]\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field under cfg_attr",
			code: use + "pub struct Env {\n    #[cfg_attr(unix, allow(dead_code))]\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field under cfg that a Deref target's field replaces",
			code: use + "use std::ops::Deref;\n\npub struct Other;\n\nimpl Other {\n    pub fn pending_ids(&self) -> Vec<u32> {\n        Vec::new()\n    }\n}\n\npub struct Inner {\n    handle: Other,\n}\n\npub struct Env {\n    #[cfg(unix)]\n    handle: Tools,\n    inner: Inner,\n}\n\nimpl Deref for Env {\n    type Target = Inner;\n\n    fn deref(&self) -> &Inner {\n        &self.inner\n    }\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			line: "env.handle.pending_ids",
			want: none,
		},
		{
			name: "a field under a raw cfg",
			code: use + "pub struct Env {\n    #[r#cfg(unix)]\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field after a duplicated field under cfg",
			code: use + "pub struct Env {\n    #[cfg(unix)]\n    other: u8,\n    #[cfg(not(unix))]\n    other: u16,\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field under a tool attribute",
			code: use + "pub struct Env {\n    #[rustfmt::skip]\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field under another attribute",
			code: use + "pub struct Env {\n    #[allow(dead_code)]\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a field after a field under cfg",
			code: use + "pub struct Env {\n    #[cfg(unix)]\n    other: u8,\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a chain with spaces",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run(env: &Env) {\n    env . handle.pending_ids();\n}\n",
			want: found,
		},
		{
			name: "a chain split across lines",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run(ctxv: &Env) {\n    ctxv\n        // the tools\n        .handle\n        .pending_ids();\n}\n",
			line: ".pending_ids",
			want: found,
		},
		{
			name: "a tuple field in the chain, after a field",
			code: use + "pub struct Ctx(Tools);\n\npub struct Env {\n    ctx: Ctx,\n}\n\npub fn run(env: &Env) {\n    env.ctx.0.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field of an enum",
			code: use + "pub enum Env {\n    A,\n}\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a call in the chain",
			code: use + "pub struct Ctx {\n    tools: Tools,\n}\n\npub struct Runner {\n    ctx: Ctx,\n}\n\nimpl Runner {\n    pub fn ctx(&self) -> &Ctx {\n        &self.ctx\n    }\n\n    pub fn finish(&self) {\n        let ids = self.ctx().tools.pending_ids();\n    }\n}\n",
			want: none,
		},
		{
			name: "an index in the chain",
			code: use + "pub struct Ctx {\n    items: Vec<Tools>,\n}\n\npub fn run(ctx: &Ctx) {\n    ctx.items[0].pending_ids();\n}\n",
			want: none,
		},
		{
			name: "an unknown root",
			code: use + "pub struct Env {\n    handle: Tools,\n}\n\npub fn run() {\n    let env = make();\n    env.handle.pending_ids();\n}\n",
			want: none,
		},
		{
			name: "a field type the caller imports and the struct's file binds elsewhere",
			code: use + "use crate::env::Env;\n\npub fn run(env: &Env) {\n    env.handle.pending_ids();\n}\n",
			files: map[string]string{
				"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nother = \"1\"\n",
				"src/env.rs": "use other::Tools;\n\npub struct Env {\n    pub handle: Tools,\n}\n",
			},
			want: none,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/tools.rs": tools,
				"src/run.rs":   tt.code,
			}
			maps.Copy(repo, tt.files)

			line := lineOf(t, tt.code, cmp.Or(tt.line, call))
			got := findRelated(t, repo, addDiff(repo, "src/run.rs", line, line), RelatedOptions{})

			if tt.want == nil {
				// No method of the name is shown: neither Tools's nor another
				// type's, as a wrong guess would be.
				for _, l := range labels(got) {
					assert.NotContains(t, l, "definition of pending_ids")
				}
				return
			}

			assert.Subset(t, labels(got), tt.want)
		})
	}
}
