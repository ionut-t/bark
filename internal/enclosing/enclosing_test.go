package enclosing

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
)

// declarationsAt returns the enclosing declarations a review shows for a diff
// that replaces each of lines (1-based, ascending) of source, the file's new
// side.
func declarationsAt(t *testing.T, path string, source []byte, lines ...int) []string {
	t.Helper()

	sourceLines := strings.Split(string(source), "\n")
	var diff strings.Builder
	fmt.Fprintf(&diff, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", path, path, path, path)
	for _, n := range lines {
		fmt.Fprintf(&diff, "@@ -%d +%d @@\n-old\n+%s\n", n, n, sourceLines[n-1])
	}
	read := func(context.Context, string) ([]byte, error) { return source, nil }

	got, err := DeclarationsForDiff(t.Context(), diff.String(), read)
	require.NoError(t, err)
	require.Empty(t, got.Dropped)

	var texts []string
	for _, d := range got.decls {
		texts = append(texts, d.text)
	}
	return texts
}

func TestDeclarations_Go(t *testing.T) {
	source := []byte(`package main

import "fmt"

type User struct {
	Name string
}

func main() {
	fmt.Println("Hello, World!")
}
`)

	// Line 10: fmt.Println("Hello, World!") -> belongs to func main()
	snippets := declarationsAt(t, "main.go", source, 10)

	expected := []string{
		"func main() {\n\tfmt.Println(\"Hello, World!\")\n}",
	}

	assert.Equal(t, expected, snippets)
}

func TestDeclarations_Typescript(t *testing.T) {
	source := []byte(`class Greeting {
    greet() {
        console.log("Hello");
    }
}
`)

	// Line 3: console.log("Hello") -> belongs to greet() method
	snippets := declarationsAt(t, "greet.ts", source, 3)

	expected := []string{
		"greet() {\n        console.log(\"Hello\");\n    }",
	}

	assert.Equal(t, expected, snippets)
}

func TestDeclarations_Python(t *testing.T) {
	source := []byte(`def hello():
    print("hello world")
`)

	// Line 2: print("hello world") -> belongs to def hello()
	snippets := declarationsAt(t, "hello.py", source, 2)

	expected := []string{
		"def hello():\n    print(\"hello world\")",
	}

	assert.Equal(t, expected, snippets)
}

func TestModifiedLinesFromDiff(t *testing.T) {
	diffText := `diff --git a/main.go b/main.go
index 1234567..89abcdf 100644
--- a/main.go
+++ b/main.go
@@ -5,4 +5,5 @@
  type User struct {
  	Name string
  }
  
  func main() {
+	fmt.Println("Hello, World!")
  }
`

	modified := ModifiedLinesFromDiff(diffText)
	expected := map[string][]int{
		"main.go": {10},
	}

	assert.Equal(t, expected, modified)
}

func TestModifiedLinesFromDiff_SkipsAddedAndDeletedFiles(t *testing.T) {
	diffText := `diff --git a/new.go b/new.go
new file mode 100644
index 0000000..89abcdf
--- /dev/null
+++ b/new.go
@@ -0,0 +1,3 @@
+package main
+
+func added() {}
diff --git a/gone.go b/gone.go
deleted file mode 100644
index 89abcdf..0000000
--- a/gone.go
+++ /dev/null
@@ -1,3 +0,0 @@
-package main
-
-func removed() {}
diff --git a/edited.go b/edited.go
index 1234567..89abcdf 100644
--- a/edited.go
+++ b/edited.go
@@ -5,4 +5,5 @@
 func main() {
+	fmt.Println("Hello")
 }
`

	modified := ModifiedLinesFromDiff(diffText)

	// Added (new.go) and deleted (gone.go) files are fully present in the diff
	// already, so they must not be enriched. Only the edited file is reported.
	expected := map[string][]int{
		"edited.go": {6},
	}

	assert.Equal(t, expected, modified)
}

func TestModifiedLinesFromDiff_QuotedAndSpacedPaths(t *testing.T) {
	// Git quotes paths containing non-ASCII characters (core.quotepath=true),
	// escaping bytes as octal. Such headers must not leak the previous file's
	// state, and lines must be attributed to the unquoted path. Paths with
	// spaces are emitted unquoted and must also resolve correctly.
	diffText := "diff --git a/first.go b/first.go\n" +
		"index 1234567..89abcdf 100644\n" +
		"--- a/first.go\n" +
		"+++ b/first.go\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package main\n" +
		"+var a = 1\n" +
		" \n" +
		"diff --git \"a/caf\\303\\251.go\" \"b/caf\\303\\251.go\"\n" +
		"index 1234567..89abcdf 100644\n" +
		"--- \"a/caf\\303\\251.go\"\n" +
		"+++ \"b/caf\\303\\251.go\"\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package main\n" +
		"+var b = 2\n" +
		" \n" +
		"diff --git a/my file.go b/my file.go\n" +
		"index 1234567..89abcdf 100644\n" +
		"--- a/my file.go\n" +
		"+++ b/my file.go\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package main\n" +
		"+var c = 3\n" +
		" \n"

	modified := ModifiedLinesFromDiff(diffText)
	expected := map[string][]int{
		"first.go":   {2},
		"café.go":    {2},
		"my file.go": {2},
	}

	assert.Equal(t, expected, modified)
}

// Git ends a "--- "/"+++ " line with a tab when the path has a space, so
// the path is the same with and without the tab.
func TestModifiedLinesFromDiff_PathWithSpaceEndsWithTab(t *testing.T) {
	diffText := "diff --git a/my file.go b/my file.go\n" +
		"index 1234567..89abcdf 100644\n" +
		"--- a/my file.go\t\n" +
		"+++ b/my file.go\t\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package main\n" +
		"+var c = 3\n" +
		" \n"

	assert.Equal(t, map[string][]int{"my file.go": {2}}, ModifiedLinesFromDiff(diffText))
	assert.Equal(t, map[string]bool{"my file.go": true}, diffs.ChangedFiles(diffText))
	assert.Equal(t, map[string]map[int]bool{"my file.go": {2: true}}, diffs.AddedLines(diffText))
}

func TestModifiedLinesFromDiff_ConsecutiveDeletionsDeduped(t *testing.T) {
	diffText := `diff --git a/main.go b/main.go
index 1234567..89abcdf 100644
--- a/main.go
+++ b/main.go
@@ -5,6 +5,3 @@
 func main() {
-	a()
-	b()
-	c()
 	d()
 }
`

	// All three deleted lines map to the same following line (6); it must be
	// recorded once, not three times.
	modified := ModifiedLinesFromDiff(diffText)
	expected := map[string][]int{
		"main.go": {6},
	}

	assert.Equal(t, expected, modified)
}

func TestDeclarations_AngularComponent(t *testing.T) {
	source := []byte(`import { Component, signal } from '@angular/core';

@Component({
  selector: 'app-counter',
  templateUrl: './counter.component.html',
})
export class CounterComponent {
  count = signal(0);

  increment(): void {
    this.count.update((c) => c + 1);
  }
}
`)

	// Line 11: this.count.update(...) -> belongs to the increment() method.
	snippets := declarationsAt(t, "counter.component.ts", source, 11)

	expected := []string{
		"increment(): void {\n    this.count.update((c) => c + 1);\n  }",
	}

	assert.Equal(t, expected, snippets)

	// Line 8: the count field -> resolves up to the class declaration only.
	// The @Component decorator is deliberately excluded: class-body changes
	// shouldn't drag decorator metadata (potentially a large inline template)
	// into the snippet.
	snippets = declarationsAt(t, "counter.component.ts", source, 8)

	expected = []string{
		"class CounterComponent {\n  count = signal(0);\n\n  increment(): void {\n    this.count.update((c) => c + 1);\n  }\n}",
	}

	assert.Equal(t, expected, snippets)

	// Line 4: inside the @Component decorator metadata. The decorator is a
	// sibling of class_declaration under export_statement, so the change
	// resolves to the full decorated class.
	snippets = declarationsAt(t, "counter.component.ts", source, 4)

	expected = []string{
		"@Component({\n  selector: 'app-counter',\n  templateUrl: './counter.component.html',\n})\nexport class CounterComponent {\n  count = signal(0);\n\n  increment(): void {\n    this.count.update((c) => c + 1);\n  }\n}",
	}

	assert.Equal(t, expected, snippets)
}

func TestDeclarations_AngularInlineTemplateAndStyles(t *testing.T) {
	source := []byte("import { Component } from '@angular/core';\n" +
		"\n" +
		"@Component({\n" +
		"  selector: 'app-badge',\n" +
		"  template: `\n" +
		"    <span class=\"badge\">\n" +
		"      {{ label }}\n" +
		"    </span>\n" +
		"  `,\n" +
		"  styles: [`\n" +
		"    .badge {\n" +
		"      color: red;\n" +
		"    }\n" +
		"  `],\n" +
		"})\n" +
		"export class BadgeComponent {\n" +
		"  label = 'New';\n" +
		"}\n")

	// Inline templates and styles are template strings in the typescript
	// grammar, not parsed HTML/CSS, so changes inside them resolve to the
	// full decorated component via its export_statement. Line 7 is the
	// {{ label }} interpolation, line 12 a CSS property; both map to the same
	// component, which must be emitted once.
	snippets := declarationsAt(t, "badge.component.ts", source, 7, 12)

	expected := []string{
		"@Component({\n  selector: 'app-badge',\n  template: `\n    <span class=\"badge\">\n      {{ label }}\n    </span>\n  `,\n  styles: [`\n    .badge {\n      color: red;\n    }\n  `],\n})\nexport class BadgeComponent {\n  label = 'New';\n}",
	}

	assert.Equal(t, expected, snippets)

	// Line 17: the label field, unrelated to the template. It must resolve to
	// the class body only, without dragging the inline template and styles in.
	snippets = declarationsAt(t, "badge.component.ts", source, 17)

	expected = []string{
		"class BadgeComponent {\n  label = 'New';\n}",
	}

	assert.Equal(t, expected, snippets)
}

func TestDeclarations_AngularTemplate(t *testing.T) {
	source := []byte(`<div class="counter">
  <h1>Counter</h1>
  <button (click)="increment()">
    Count: {{ count() }}
  </button>
  @if (count() > 0) {
    <p>Positive</p>
  }
</div>
`)

	// Line 4: the {{ count() }} interpolation -> belongs to the enclosing
	// <button> element, event binding syntax included. The plain filename
	// matters: Angular templates have no reliable naming convention, so all
	// html files are parsed with the angular grammar.
	snippets := declarationsAt(t, "example.html", source, 4)

	expected := []string{
		"<button (click)=\"increment()\">\n    Count: {{ count() }}\n  </button>",
	}

	assert.Equal(t, expected, snippets)

	// Line 7: element inside an @if control-flow block. The angular grammar
	// parses the block properly (the plain html grammar truncates the tree at
	// the first control-flow block), so the smallest enclosing element still
	// resolves.
	//
	// This calls declarations itself: a review leaves an element that is all
	// on the changed line out, as the diff shows it whole.
	blocks, err := declarations("example.html", source, []int{7}, nil, nil)
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	assert.Equal(t, "<p>Positive</p>", blocks[0].text)
}

func TestDeclarations_PlainHtml(t *testing.T) {
	source := []byte(`<body>
  <ul class="list">
    <li>one</li>
    <li>two &amp; {{ not angular }}</li>
  </ul>
</body>
`)

	// Non-Angular HTML goes through the angular grammar too; element
	// resolution must be unaffected, even next to text the grammar cannot
	// read as an Angular expression (the handlebars-style interpolation).
	//
	// This calls declarations itself: a review leaves an element that is all
	// on the changed line out, as the diff shows it whole.
	blocks, err := declarations("page.html", source, []int{3}, nil, nil)
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	assert.Equal(t, "<li>one</li>", blocks[0].text)
}

func TestDeclarations_Tsx(t *testing.T) {
	source := []byte(`class Widget {
    render() {
        return <div>Hello</div>;
    }
}
`)

	// Line 3: the JSX return -> belongs to the render() method. The .tsx
	// extension resolves to the distinct "tsx" grammar, which must map to the
	// same structural node types as typescript.
	snippets := declarationsAt(t, "widget.tsx", source, 3)

	expected := []string{
		"render() {\n        return <div>Hello</div>;\n    }",
	}

	assert.Equal(t, expected, snippets)
}

// A declaration whose every line is added is already shown whole in the
// diff, so repeating it as enclosing context only adds tokens (C1: 46% of
// enclosing blocks on 14 of Bark's commits). One with an unchanged line
// still gives context the diff lacks.
func TestDeclarationsForDiff_SkipsWhollyAddedDeclarations(t *testing.T) {
	src := "package app\n" + //    1
		"\n" + //                  2
		"func old() int {\n" + //  3
		"\tx := 1\n" + //          4 added
		"\treturn x\n" + //        5
		"}\n" + //                 6
		"\n" + //                  7 added
		"func added() int {\n" + // 8 added
		"\treturn 2\n" + //        9 added
		"}\n" //                   10 added
	diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n" +
		"@@ -3,3 +3,4 @@\n func old() int {\n+\tx := 1\n \treturn x\n }\n" +
		"@@ -6,0 +7,4 @@\n+\n+func added() int {\n+\treturn 2\n+}\n"
	read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }

	got, err := DeclarationsForDiff(t.Context(), diff, read)
	require.NoError(t, err)

	assert.Contains(t, got.Text, "func old() int {")
	assert.NotContains(t, got.Text, "func added() int {")
}

func TestDeclarationsForDiff_OnlyWhollyAddedDeclarations(t *testing.T) {
	src := "package app\n\nfunc added() int {\n\treturn 2\n}\n"
	diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n" +
		"@@ -1,0 +2,4 @@\n+\n+func added() int {\n+\treturn 2\n+}\n"
	read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }

	got, err := DeclarationsForDiff(t.Context(), diff, read)
	require.NoError(t, err)
	assert.Empty(t, got.Text, "no section header without a declaration to show")
}

// A deletion maps to the line after it (ModifiedLinesFromDiff). When that
// is a declaration's first line, the deletion was above the declaration, not
// in it: what was deleted is the enclosing declaration's, if any.
func TestDeclarationsForDiff_DeletionAboveADeclaration(t *testing.T) {
	declsFor := func(t *testing.T, src, diff string) string {
		t.Helper()
		read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }
		got, err := DeclarationsForDiff(t.Context(), diff, read)
		require.NoError(t, err)
		return got.Text
	}

	t.Run("a function deleted above it", func(t *testing.T) {
		src := "package app\n\nfunc kept() int {\n\treturn 1\n}\n"
		diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n" +
			"@@ -3,5 +3,1 @@\n-func old() int {\n-\treturn 0\n-}\n-\n func kept() int {\n"
		assert.Empty(t, declsFor(t, src, diff))
	})

	t.Run("its doc comment deleted", func(t *testing.T) {
		src := "package app\n\nfunc kept() int {\n\treturn 1\n}\n"
		diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n" +
			"@@ -3,2 +3,1 @@\n-// kept is one.\n func kept() int {\n"
		assert.Empty(t, declsFor(t, src, diff))
	})

	t.Run("a method deleted above it shows the class", func(t *testing.T) {
		src := "export class Facade {\n  load() {\n    return 1;\n  }\n}\n"
		diff := "diff --git a/f.ts b/f.ts\n--- a/f.ts\n+++ b/f.ts\n" +
			"@@ -2,5 +2,1 @@\n-  loadOld() {\n-    return 0;\n-  }\n-\n   load() {\n"
		assert.Contains(t, declsFor(t, src, diff), "class Facade {\n  load() {")
	})

	t.Run("a line deleted inside it", func(t *testing.T) {
		src := "package app\n\nfunc kept() int {\n\treturn 1\n}\n"
		diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n" +
			"@@ -4,2 +4,1 @@\n-\t_ = 0\n \treturn 1\n"
		assert.Contains(t, declsFor(t, src, diff), "func kept() int {")
	})

	t.Run("a function deleted between two, in a diff without context", func(t *testing.T) {
		src := "package app\n\nfunc before() int {\n\treturn 1\n}\n\nfunc after() int {\n\treturn 2\n}\n"
		diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n" +
			"@@ -6,4 +5,0 @@\n-\n-func old() int {\n-\treturn 0\n-}\n"
		assert.Empty(t, declsFor(t, src, diff))
	})

	t.Run("its decorator deleted", func(t *testing.T) {
		src := "def kept():\n    return 1\n"
		diff := "diff --git a/a.py b/a.py\n--- a/a.py\n+++ b/a.py\n" +
			"@@ -1,2 +1,1 @@\n-@staticmethod\n def kept():\n"
		assert.Contains(t, declsFor(t, src, diff), "def kept():")
	})
}

// The dry run and BARK_DEBUG report what the line cap leaves out (C4), so
// it can be measured: each dropped declaration's file, name, size and how
// many of the diff's changed lines it holds.
func TestDeclarationsForDiff_ReportsDroppedDeclarations(t *testing.T) {
	// a.go: nine 100-line functions with every body line changed, denser
	// than b.go's blocks; eight fill the 800-line cap.
	type fn = struct {
		name           string
		lines, changed int
	}
	var funcs []fn
	for i := range 9 {
		funcs = append(funcs, fn{fmt.Sprintf("f%d", i), 100, 98})
	}
	a, aDiff := goFuncs("a.go", funcs...)
	var diff strings.Builder
	diff.WriteString(aDiff)
	b := "package app\n" + //            1
		"\n" + //                        2
		"type Config struct {\n" + //    3
		"\tName string\n" + //           4 changed
		"\tPort int\n" + //              5 changed
		"}\n" + //                       6
		"\n" + //                        7
		"func (s *Server) Handle() {\n" + // 8
		"\ts.n++\n" + //                 9 changed
		"}\n" //                         10
	diff.WriteString("diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n" +
		"@@ -4,2 +4,2 @@\n-\tName int\n-\tPort string\n+\tName string\n+\tPort int\n" +
		"@@ -9 +9 @@\n-\ts.n--\n+\ts.n++\n")
	files := map[string]string{"a.go": a, "b.go": b}
	read := func(_ context.Context, path string) ([]byte, error) { return []byte(files[path]), nil }

	got, err := DeclarationsForDiff(t.Context(), diff.String(), read)
	require.NoError(t, err)

	assert.Contains(t, got.Text, "func f7() {")
	assert.NotContains(t, got.Text, "func f8() {")
	assert.NotContains(t, got.Text, "### File: b.go")
	assert.Equal(t, []Dropped{
		{File: "a.go", Name: "f8", Lines: 100, Changed: 98},
		{File: "b.go", Name: "Config", Lines: 4, Changed: 2},
		{File: "b.go", Name: "(*Server).Handle", Lines: 3, Changed: 1},
	}, got.Dropped)
	assert.Equal(t, "3 enclosing declarations (107 lines) over the 800-line cap left out\n"+
		"  a.go f8: 100 lines, 98 changed\n"+
		"  b.go Config: 4 lines, 2 changed\n"+
		"  b.go (*Server).Handle: 3 lines, 1 changed", got.DroppedSummary())
	assert.Empty(t, Context{Text: "x"}.DroppedSummary())
}

// goFuncs builds a Go file of functions and a diff adding the first changed
// lines of each body; lines counts the whole function.
func goFuncs(path string, funcs ...struct {
	name           string
	lines, changed int
}) (src, diff string) {
	var s, d strings.Builder
	s.WriteString("package app\n")
	fmt.Fprintf(&d, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", path, path, path, path)
	line := 2
	for _, f := range funcs {
		fmt.Fprintf(&s, "\nfunc %s() {\n", f.name)
		line += 2 // blank line, signature
		fmt.Fprintf(&d, "@@ -%d,0 +%d,%d @@\n", line-1, line, f.changed)
		for i := range f.lines - 2 {
			s.WriteString("\t_ = 0\n")
			if i < f.changed {
				d.WriteString("+\t_ = 0\n")
			}
			line++
		}
		s.WriteString("}\n")
		line++
	}
	return s.String(), d.String()
}

// The cap keeps the declarations with the most changed lines per line, not
// the first in path order (C4: 82% of changed lines covered on Bark's four
// capped diffs vs 51%). Kept ones still print grouped by file in path order.
func TestDeclarationsForDiff_PrefersDenseDeclarations(t *testing.T) {
	type fn = struct {
		name           string
		lines, changed int
	}
	// In path order big would take the room and dense would be cut.
	a, aDiff := goFuncs("a.go", fn{"small", 10, 5}, fn{"big", 790, 1})
	b, bDiff := goFuncs("b.go", fn{"dense", 20, 10})
	files := map[string]string{"a.go": a, "b.go": b}
	read := func(_ context.Context, path string) ([]byte, error) { return []byte(files[path]), nil }

	got, err := DeclarationsForDiff(t.Context(), aDiff+bDiff, read)
	require.NoError(t, err)

	assert.Equal(t, []Dropped{{File: "a.go", Name: "big", Lines: 790, Changed: 1}}, got.Dropped)
	small := strings.Index(got.Text, "func small() {")
	fileB := strings.Index(got.Text, "### File: b.go")
	dense := strings.Index(got.Text, "func dense() {")
	require.True(t, small >= 0 && fileB >= 0 && dense >= 0, got.Text)
	assert.Less(t, small, fileB, "a.go's blocks print before b.go's")
	assert.Less(t, fileB, dense)
}

// A name taken from a declaration's first line is cut to maxNameLen
// characters, never inside a multi-byte one (PR #198 review).
func TestTruncateName(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", maxNameLen+5)
	tests := []struct {
		name, in, want string
	}{
		{"short", "<p>Café</p>", "<p>Café</p>"},
		{"exactly the limit", strings.Repeat("é", maxNameLen), strings.Repeat("é", maxNameLen)},
		{"multi-byte past the limit", long, strings.Repeat("é", maxNameLen) + "…"},
		{"byte limit inside a character", "a" + long, "a" + strings.Repeat("é", maxNameLen-1) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := truncateName(tt.in)
			assert.Equal(t, tt.want, got)
			assert.True(t, utf8.ValidString(got))
		})
	}
}

func TestDeclarations_DropsNestedBlocks(t *testing.T) {
	t.Run("class and methods", func(t *testing.T) {
		src := []byte(`class Service {
  private ready = true;

  load() {
    return this.ready;
  }

  save(v: boolean) {
    this.ready = v;
  }
}
`)
		// Line 2 hits the class body; lines 5 and 9 hit its methods.
		// Only the enclosing class should be emitted.
		snippets := declarationsAt(t, "service.ts", src, 2, 5, 9)
		assert.Equal(t, []string{strings.TrimSpace(string(src))}, snippets)
	})

	t.Run("nested arrow functions", func(t *testing.T) {
		src := []byte(`suite("orders", () => {
  test("first", async () => {
    return 1;
  });
  resetState();
  test("second", async () => {
    return 2;
  });
});
`)
		// Line 3 hits the first inner arrow before line 5 hits the outer arrow,
		// and line 7 hits the second inner arrow after it.
		snippets := declarationsAt(t, "orders.test.ts", src, 3, 5, 7)
		expected := []string{
			"() => {\n  test(\"first\", async () => {\n    return 1;\n  });\n  resetState();\n  test(\"second\", async () => {\n    return 2;\n  });\n}",
		}
		assert.Equal(t, expected, snippets)
	})

	t.Run("sibling methods not dropped", func(t *testing.T) {
		src := []byte(`class Service {
  private ready = true;

  load() {
    return this.ready;
  }

  save(v: boolean) {
    this.ready = v;
  }
}
`)
		snippets := declarationsAt(t, "service.ts", src, 5, 9)
		expected := []string{
			"load() {\n    return this.ready;\n  }",
			"save(v: boolean) {\n    this.ready = v;\n  }",
		}
		assert.Equal(t, expected, snippets)
	})
}

func TestDeclarationsForDiff_PrefersProductionOverTestFiles(t *testing.T) {
	type fn = struct {
		name           string
		lines, changed int
	}

	t.Run("go test vs production", func(t *testing.T) {
		// a_test.go is alphabetically first and denser than b.go, but b.go is
		// production code and must stay ahead of test blocks under the 800-line cap.
		testSrc, testDiff := goFuncs("a_test.go", fn{"testOne", 300, 250}, fn{"testTwo", 300, 250})
		prodSrc, prodDiff := goFuncs("b.go", fn{"prodOne", 250, 50}, fn{"prodTwo", 250, 50})
		files := map[string]string{"a_test.go": testSrc, "b.go": prodSrc}
		read := func(_ context.Context, path string) ([]byte, error) { return []byte(files[path]), nil }

		got, err := DeclarationsForDiff(t.Context(), testDiff+prodDiff, read)
		require.NoError(t, err)

		assert.Contains(t, got.Text, "func prodOne() {")
		assert.Contains(t, got.Text, "func prodTwo() {")
		assert.Contains(t, got.Text, "func testOne() {")
		assert.NotContains(t, got.Text, "func testTwo() {")
		assert.Equal(t, []Dropped{{File: "a_test.go", Name: "testTwo", Lines: 300, Changed: 250}}, got.Dropped)
	})

	jsFuncs := func(path string, funcs ...fn) (string, string) {
		var s, d strings.Builder
		fmt.Fprintf(&d, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", path, path, path, path)
		line := 1
		for _, f := range funcs {
			fmt.Fprintf(&s, "function %s() {\n", f.name)
			line++
			fmt.Fprintf(&d, "@@ -%d,0 +%d,%d @@\n", line-1, line, f.changed)
			for i := range f.lines - 2 {
				s.WriteString("  return 0;\n")
				if i < f.changed {
					d.WriteString("+  return 0;\n")
				}
				line++
			}
			s.WriteString("}\n\n")
			line += 2
		}
		return s.String(), d.String()
	}

	t.Run("ts __tests__ vs production", func(t *testing.T) {
		testPath := "src/__tests__/service.integration-test.ts"
		prodPath := "src/service.ts"
		testSrc, testDiff := jsFuncs(testPath, fn{"testOne", 300, 250}, fn{"testTwo", 300, 250})
		prodSrc, prodDiff := jsFuncs(prodPath, fn{"prodOne", 250, 50}, fn{"prodTwo", 250, 50})
		files := map[string]string{testPath: testSrc, prodPath: prodSrc}
		read := func(_ context.Context, path string) ([]byte, error) { return []byte(files[path]), nil }

		got, err := DeclarationsForDiff(t.Context(), testDiff+prodDiff, read)
		require.NoError(t, err)

		assert.Contains(t, got.Text, "function prodOne() {")
		assert.Contains(t, got.Text, "function prodTwo() {")
		assert.Contains(t, got.Text, "function testOne() {")
		assert.NotContains(t, got.Text, "function testTwo() {")
		assert.Equal(t, []Dropped{{File: testPath, Name: "testTwo", Lines: 300, Changed: 250}}, got.Dropped)
	})

	t.Run("conventional test directory vs production", func(t *testing.T) {
		testPath := "test/service.js"
		prodPath := "src/service.js"
		testSrc, testDiff := jsFuncs(testPath, fn{"testOne", 300, 250}, fn{"testTwo", 300, 250})
		prodSrc, prodDiff := jsFuncs(prodPath, fn{"prodOne", 250, 50}, fn{"prodTwo", 250, 50})
		files := map[string]string{testPath: testSrc, prodPath: prodSrc}
		read := func(_ context.Context, path string) ([]byte, error) { return []byte(files[path]), nil }

		got, err := DeclarationsForDiff(t.Context(), testDiff+prodDiff, read)
		require.NoError(t, err)

		assert.Contains(t, got.Text, "function prodOne() {")
		assert.Contains(t, got.Text, "function prodTwo() {")
		assert.Contains(t, got.Text, "function testOne() {")
		assert.NotContains(t, got.Text, "function testTwo() {")
		assert.Equal(t, []Dropped{{File: testPath, Name: "testTwo", Lines: 300, Changed: 250}}, got.Dropped)
	})
}

func TestDeclarationsForDiff_NestedBlocksUnderBudget(t *testing.T) {
	t.Run("keeps inner block when enclosing block exceeds budget", func(t *testing.T) {
		var src strings.Builder
		src.WriteString("class BigService {\n")
		src.WriteString("  private ready = false;\n")
		src.WriteString("  compute(v: number) {\n")
		src.WriteString("    this.ready = true;\n")
		src.WriteString("    return v + 1;\n")
		src.WriteString("  }\n")
		filler := 805
		for range filler {
			src.WriteString("  // filler\n")
		}
		src.WriteString("}\n")
		totalLines := 7 + filler

		diff := "diff --git a/service.ts b/service.ts\n" +
			"--- a/service.ts\n" +
			"+++ b/service.ts\n" +
			"@@ -2,3 +2,3 @@\n" +
			"-  private ready = true;\n" +
			"+  private ready = false;\n" +
			"   compute(v: number) {\n" +
			"-    this.ready = false;\n" +
			"+    this.ready = true;\n"
		read := func(context.Context, string) ([]byte, error) { return []byte(src.String()), nil }

		got, err := DeclarationsForDiff(t.Context(), diff, read)
		require.NoError(t, err)

		assert.Contains(t, got.Text, "compute(v: number) {")
		assert.NotContains(t, got.Text, "class BigService {")
		assert.Equal(t, []Dropped{{File: "service.ts", Name: "BigService", Lines: totalLines, Changed: 2}}, got.Dropped)
	})

	t.Run("emits enclosing block without repeating denser inner method", func(t *testing.T) {
		src := `class SmallService {
  private ready = false;

  compute(v: number) {
    v += 1;
    v += 2;
    v += 3;
    return v;
  }

  helper() {
    return this.ready;
  }
}
`
		diff := "diff --git a/service.ts b/service.ts\n" +
			"--- a/service.ts\n" +
			"+++ b/service.ts\n" +
			"@@ -2,6 +2,6 @@\n" +
			"-  private ready = true;\n" +
			"+  private ready = false;\n" +
			" \n" +
			"   compute(v: number) {\n" +
			"-    v += 0;\n" +
			"-    v += 0;\n" +
			"-    v += 0;\n" +
			"+    v += 1;\n" +
			"+    v += 2;\n" +
			"+    v += 3;\n"
		read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }

		got, err := DeclarationsForDiff(t.Context(), diff, read)
		require.NoError(t, err)

		assert.Contains(t, got.Text, "class SmallService {")
		assert.Equal(t, 1, strings.Count(got.Text, "compute(v: number)"))
		assert.Empty(t, got.Dropped)
	})
}

func makeLines(from, count int) []int {
	lines := make([]int, count)
	for i := range count {
		lines[i] = from + i
	}
	return lines
}

func makeTestBlock(name string, lines int, changedLines []int, start, end uint32) block {
	text := name
	if lines > 1 {
		text += strings.Repeat("\n_", lines-1)
	}
	return block{
		text:         text,
		name:         name,
		start:        start,
		end:          end,
		changedLines: changedLines,
	}
}

func TestKeepDensest_RanksParentUpgradeByMarginalDensity(t *testing.T) {
	t.Run("low marginal parent does not crowd out unrelated block", func(t *testing.T) {
		files := []string{"a.go", "b.go"}
		perFile := [][]block{
			{
				makeTestBlock("method", 400, makeLines(1, 380), 10, 410),
				makeTestBlock("class", 750, makeLines(1, 381), 0, 750),
			},
			{
				makeTestBlock("unrelated", 400, makeLines(1, 180), 0, 400),
			},
		}

		active := keepDensest(files, perFile, 800)

		assert.Equal(t, [][]int{{0}, {0}}, active, "dense method and unrelated block should fit alongside each other")
	})

	t.Run("high marginal parent upgrade wins over less dense unrelated block", func(t *testing.T) {
		files := []string{"a.go", "b.go"}
		perFile := [][]block{
			{
				makeTestBlock("method", 400, makeLines(1, 380), 10, 410),
				makeTestBlock("class", 500, makeLines(1, 470), 0, 500),
			},
			{
				makeTestBlock("unrelated", 400, makeLines(1, 180), 0, 400),
			},
		}

		active := keepDensest(files, perFile, 800)

		assert.Equal(t, [][]int{{1}, nil}, active, "parent adding 90 changed lines in 100 lines should replace method and win")
	})

	t.Run("tie-break priority increase favors enclosing class", func(t *testing.T) {
		files := []string{"a.go", "b.go"}
		perFile := [][]block{
			{
				makeTestBlock("method", 100, makeLines(1, 50), 10, 110),
				makeTestBlock("class", 200, makeLines(1, 100), 0, 200),
			},
			{
				makeTestBlock("unrelated", 150, makeLines(1, 75), 0, 150),
			},
		}

		active := keepDensest(files, perFile, 250)

		assert.Equal(t, [][]int{{1}, nil}, active, "class with marginal 100 lines beats 150-line unrelated block on density tie")
	})

	t.Run("zero-cost parent upgrade still runs at zero remaining budget", func(t *testing.T) {
		files := []string{"a.go", "b.go"}
		perFile := [][]block{
			{
				makeTestBlock("a", 1, []int{1}, 1, 2),
				makeTestBlock("b", 1, []int{1}, 3, 4),
				makeTestBlock("parent", 2, []int{1}, 0, 5),
			},
			{
				makeTestBlock("unrelated", 1, nil, 0, 5),
			},
		}

		active := keepDensest(files, perFile, 2)

		assert.Equal(t, [][]int{{2}, nil}, active, "parent with addLines == 0 should replace children even when budget is 0")
	})

	t.Run("shared modified boundary line not double-counted", func(t *testing.T) {
		files := []string{"a.go", "b.go"}
		perFile := [][]block{
			{
				makeTestBlock("a", 10, []int{1, 2, 3}, 10, 50),
				makeTestBlock("b", 10, []int{3, 4, 5}, 50, 90),
				makeTestBlock("parent", 30, []int{1, 2, 3, 4, 5, 6, 7}, 0, 150),
			},
			{
				makeTestBlock("other", 10, []int{1}, 0, 50),
			},
		}

		active := keepDensest(files, perFile, 30)

		assert.Equal(t, [][]int{{2}, nil}, active, "parent has 2 uncovered changed lines so 2/10 beats other's 1/10")
	})

	t.Run("multi-level ancestor demotion preserves heap order", func(t *testing.T) {
		files := []string{"a.go", "b.go"}
		perFile := [][]block{
			{
				makeTestBlock("parent", 20, makeLines(1, 12), 5, 25),
				makeTestBlock("grandparent", 25, makeLines(1, 12), 0, 30),
				makeTestBlock("child", 10, makeLines(1, 10), 10, 20),
			},
			{
				makeTestBlock("low", 10, makeLines(1, 3), 0, 10),
				makeTestBlock("high", 10, makeLines(1, 4), 10, 20),
				makeTestBlock("low2", 10, makeLines(1, 3), 20, 30),
			},
		}

		active := keepDensest(files, perFile, 20)

		assert.Equal(t, [][]int{{2}, {1}}, active, "0.40 block must remain ahead of 0.30 blocks after ancestor updates")
	})
}

func TestKeepDensest_ReclaimsChildLinesToFitParent(t *testing.T) {
	files := []string{"service.ts"}
	perFile := [][]block{
		{
			makeTestBlock("compute", 6, makeLines(1, 3), 20, 100),
			makeTestBlock("SmallService", 14, makeLines(1, 4), 0, 200),
		},
	}

	// Budget equals SmallService's exact line count: after keeping compute (6 lines),
	// only 8 lines remain, so SmallService only fits by reclaiming compute's 6 lines.
	active := keepDensest(files, perFile, 14)

	assert.Equal(t, [][]int{{1}}, active, "parent should replace child after reclaiming child's lines")
}

func TestKeepDensest_SkipsOversizedBlocks(t *testing.T) {
	files := []string{"service.ts"}
	perFile := [][]block{
		{
			makeTestBlock("LargeService", 25, makeLines(1, 25), 0, 300),
			makeTestBlock("first", 4, makeLines(1, 4), 10, 50),
			makeTestBlock("second", 5, makeLines(6, 5), 60, 120),
		},
	}

	active := keepDensest(files, perFile, 10)

	assert.Equal(t, [][]int{{1, 2}}, active, "small children should still be kept when oversized parent cannot fit")
}

func TestKeepDensest_ContainedBlocks(t *testing.T) {
	t.Parallel()

	files := []string{"a.go"}
	perFile := [][]block{
		{
			makeTestBlock("innerSameStart", 2, makeLines(1, 2), 10, 30),
			makeTestBlock("outerSameStart", 4, makeLines(1, 3), 10, 50),
			makeTestBlock("equalFirst", 3, makeLines(5, 1), 50, 80),
			makeTestBlock("equalSecond", 3, makeLines(5, 1), 50, 80),
			makeTestBlock("outerLater", 10, makeLines(10, 3), 100, 200),
			makeTestBlock("innerLater", 3, makeLines(11, 2), 120, 150),
			makeTestBlock("dupText", 2, makeLines(21, 1), 210, 230),
			makeTestBlock("dupText", 2, makeLines(24, 1), 240, 260),
		},
	}

	active := keepDensest(files, perFile, 800)

	assert.Equal(t, [][]int{{1, 2, 4, 6, 7}}, active, "only blocks inside another, or repeating its range, are left out")
}

func TestBudgetHeap_Less(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a, b budgetRef
		want bool
	}{
		{
			name: "production beats test even when test has non-positive addLines",
			a:    budgetRef{test: false, addLines: 100, addChanged: 1, lines: 100, order: 2},
			b:    budgetRef{test: true, addLines: -2, addChanged: 50, lines: 10, order: 1},
			want: true,
		},
		{
			name: "non-positive addLines beats positive addLines",
			a:    budgetRef{addLines: 0, addChanged: 0, lines: 100, order: 2},
			b:    budgetRef{addLines: 1, addChanged: 10, lines: 1, order: 1},
			want: true,
		},
		{
			name: "non-positive addLines prefers higher addChanged",
			a:    budgetRef{addLines: 0, addChanged: 3, lines: 50, order: 2},
			b:    budgetRef{addLines: -5, addChanged: 1, lines: 10, order: 1},
			want: true,
		},
		{
			name: "non-positive addLines ties on addChanged break to smaller addLines",
			a:    budgetRef{addLines: -2, addChanged: 1, lines: 50, order: 2},
			b:    budgetRef{addLines: 0, addChanged: 1, lines: 5, order: 1},
			want: true,
		},
		{
			name: "non-positive addLines ties on addChanged and addLines break to smaller lines",
			a:    budgetRef{addLines: -1, addChanged: 2, lines: 5, order: 2},
			b:    budgetRef{addLines: -1, addChanged: 2, lines: 10, order: 1},
			want: true,
		},
		{
			name: "non-positive addLines ties on addChanged, addLines, and lines break to earlier order",
			a:    budgetRef{addLines: 0, addChanged: 2, lines: 5, order: 1},
			b:    budgetRef{addLines: 0, addChanged: 2, lines: 5, order: 2},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := budgetHeap{&tt.a, &tt.b}
			assert.Equal(t, tt.want, h.Less(0, 1))
			assert.Equal(t, !tt.want, h.Less(1, 0))
		})
	}
}

func TestDeclarationsForDiff_SameTextInDistinctClassesNotDropped(t *testing.T) {
	src := `class First {
  private n = 0;

  reset() {
    this.n = 1;
  }
}

class Second {
  reset() {
    this.n = 1;
  }
}
`
	diff := "diff --git a/pair.ts b/pair.ts\n" +
		"--- a/pair.ts\n" +
		"+++ b/pair.ts\n" +
		"@@ -2,5 +2,5 @@\n" +
		"-  private n = 1;\n" +
		"+  private n = 0;\n" +
		" \n" +
		"   reset() {\n" +
		"-    this.n = 0;\n" +
		"+    this.n = 1;\n" +
		"   }\n" +
		"@@ -10,2 +10,2 @@\n" +
		"   reset() {\n" +
		"-    this.n = 0;\n" +
		"+    this.n = 1;\n"
	read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }

	got, err := DeclarationsForDiff(t.Context(), diff, read)
	require.NoError(t, err)

	assert.Contains(t, got.Text, "class First {")
	assert.Equal(t, 2, strings.Count(got.Text, "reset()"))
	assert.Empty(t, got.Dropped)

	// Both methods are also kept when neither class is shown around them.
	snippets := declarationsAt(t, "pair.ts", []byte(src), 5, 11)
	assert.Len(t, snippets, 2)
}

func TestIsTestPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		path     string
		wantPath bool
		wantFile bool
	}{
		{"a_test.go", true, true},
		{"pkg/test_helper.py", true, true},
		{"src/app.test.ts", true, true},
		{"src/App.Test.tsx", true, true},
		{"src/app.spec.tsx", true, true},
		{"__tests__/a.ts", true, true},
		{"src/__tests__/a.ts", true, true},
		{"src/__Tests__/a.ts", true, true},
		{"test/service.js", true, false},
		{"tests/integration.rs", true, false},
		{"tests/support.js", true, false},
		{"Tests/support.js", true, false},
		{"pkg/tests/helper.py", true, false},
		{"src/__tests__/../service.ts", false, false},
		{"src/tests.ts", false, false},
		{"src/attest/main.go", false, false},
		{"src/service.go", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.wantPath, diffs.IsTestPath(tt.path))
			assert.Equal(t, tt.wantFile, isTestFile(tt.path))
		})
	}
}

func TestDeclarations_PythonDecorated(t *testing.T) {
	t.Run("decorated function body, decorator, and combined edits", func(t *testing.T) {
		src := []byte(`@task(retries=3)
@cache
def run(x):
    return x + 1
`)
		want := []string{strings.TrimSpace(string(src))}

		// Line 4: inside function body -> includes both decorators.
		snippets := declarationsAt(t, "jobs.py", src, 4)
		assert.Equal(t, want, snippets)

		// Line 1: inside decorator -> includes the whole decorated definition.
		snippets = declarationsAt(t, "jobs.py", src, 1)
		assert.Equal(t, want, snippets)

		// Lines 1 and 4: decorator and body together -> emitted once.
		snippets = declarationsAt(t, "jobs.py", src, 1, 4)
		assert.Equal(t, want, snippets)

		// Name reported for the decorated block is the function's name.
		blocks, err := declarations("jobs.py", src, []int{4}, nil, nil)
		require.NoError(t, err)
		require.Len(t, blocks, 1)
		assert.Equal(t, "run", blocks[0].name)
	})

	t.Run("decorated class and undecorated method", func(t *testing.T) {
		src := []byte(`@dataclass(frozen=True)
class Item:
    count: int = 0

    def bump(self):
        return self.count + 1
`)
		// Line 3: class field -> emits the decorated class with its decorator.
		snippets := declarationsAt(t, "item.py", src, 3)
		assert.Equal(t, []string{strings.TrimSpace(string(src))}, snippets)

		// Line 6: inside undecorated method -> emits only the method, not the class.
		snippets = declarationsAt(t, "item.py", src, 6)
		assert.Equal(t, []string{"def bump(self):\n        return self.count + 1"}, snippets)
	})

	t.Run("wholly added decorated method does not emit enclosing class", func(t *testing.T) {
		src := "class Suite:\n" +
			"    def existing(self):\n" +
			"        return 1\n" +
			"\n" +
			"    @patch('mod.fn')\n" +
			"    def test_added(self, mock_fn):\n" +
			"        assert mock_fn is not None\n"
		diff := "diff --git a/test_suite.py b/test_suite.py\n" +
			"--- a/test_suite.py\n" +
			"+++ b/test_suite.py\n" +
			"@@ -4,0 +5,3 @@\n" +
			"+    @patch('mod.fn')\n" +
			"+    def test_added(self, mock_fn):\n" +
			"+        assert mock_fn is not None\n"
		read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }

		got, err := DeclarationsForDiff(t.Context(), diff, read)
		require.NoError(t, err)
		assert.Empty(t, got.Text)
	})

	t.Run("deletion above decorated function", func(t *testing.T) {
		declsFor := func(t *testing.T, src, diff string) string {
			t.Helper()
			read := func(context.Context, string) ([]byte, error) { return []byte(src), nil }
			got, err := DeclarationsForDiff(t.Context(), diff, read)
			require.NoError(t, err)
			return got.Text
		}

		src := "@cache\ndef kept():\n    return 1\n"
		diffFn := "diff --git a/a.py b/a.py\n--- a/a.py\n+++ b/a.py\n" +
			"@@ -1,4 +1,1 @@\n-def old():\n-    return 0\n-\n @cache\n"
		assert.Empty(t, declsFor(t, src, diffFn))

		srcKeep := "@keep\ndef kept():\n    return 1\n"
		diffDec := "diff --git a/a.py b/a.py\n--- a/a.py\n+++ b/a.py\n" +
			"@@ -1,2 +1,1 @@\n-@old\n @keep\n"
		assert.Contains(t, declsFor(t, srcKeep, diffDec), "@keep\ndef kept():\n    return 1")
	})
}

func TestModifiedLinesFromDiff_HunkHeaders(t *testing.T) {
	const header = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n"
	tests := []struct {
		name string
		diff string
		want map[string][]int
	}{
		{"missing counts", header + "@@ -5 +7 @@\n-a\n+b\n", map[string][]int{"a.go": {7, 7}}},
		// With no new lines, git gives the line before the deletion.
		{"a deletion without context", header + "@@ -3,2 +2,0 @@\n-a\n-b\n", map[string][]int{"a.go": {3}}},
		{"the first lines deleted without context", header + "@@ -1,2 +0,0 @@\n-a\n-b\n", map[string][]int{"a.go": {1}}},
		// The lines after a header Bark can't read have no known number.
		{"a bad header after a good hunk", header + "@@ -1 +1,2 @@\n a\n+b\n@@ nonsense @@\n+c\n", map[string][]int{"a.go": {2}}},
		{"a huge number after a good hunk", header + "@@ -1 +1,2 @@\n a\n+b\n@@ -9 +99999999999999999999 @@\n+c\n", map[string][]int{"a.go": {2}}},
		{"content that looks like a file header after a bad one", header + "@@ nonsense @@\n+++ b/fake.go\n@@ -1 +1,2 @@\n a\n+b\n", map[string][]int{}},
		{"a bad header without a space after a good hunk", header + "@@ -1 +1,2 @@\n a\n+b\n@@bad @@\n+c\n", map[string][]int{"a.go": {2}}},
		// A combined diff's lines are not credited, to its file or to the
		// one before it.
		{"a combined section after a good hunk", header + "@@ -1 +1,2 @@\n a\n+b\n" +
			"diff --cc c.go\nindex 1,2..3\n--- a/c.go\n+++ b/c.go\n@@@ -1,1 -1,1 +1,2 @@@\n  a\n++b\n", map[string][]int{"a.go": {2}}},
		{"a combined section between two files", "diff --combined c.go\nindex 1,2..3\n--- a/c.go\n+++ b/c.go\n@@@ -1,1 -1,1 +1,2 @@@\n  a\n++b\n" +
			header + "@@ -1 +1,2 @@\n a\n+b\n", map[string][]int{"a.go": {2}}},
		{"the file after a bad header", header + "@@ nonsense @@\n+c\n" + strings.ReplaceAll(header, "a.go", "b.go") + "@@ -1 +1,2 @@\n a\n+b\n", map[string][]int{"b.go": {2}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ModifiedLinesFromDiff(tt.diff))
		})
	}
}
