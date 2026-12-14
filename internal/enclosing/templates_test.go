package enclosing

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTemplateRefs(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []int
	}{
		{"an interpolation", "<p>\n  {{ save() }}\n</p>", []int{2}},
		{"an event binding", `<button (click)="save()">Save</button>`, []int{1}},
		{"a property binding and two lines", "<a [disabled]=\"!save\">\n</a>\n<b (click)='save()'></b>", []int{1, 3}},
		{"a two-way binding", `<input [(ngModel)]="save">`, []int{1}},
		{"a structural directive", `<p *ngIf="save() && ok">`, []int{1}},
		{"a control flow block", "@if (save()) {\n  <p>x</p>\n}", []int{1}},
		{"a for block's expression", "@for (x of save(); track x.id) {\n}", []int{1}},
		{"a let block", "@let n = save();\n<p>{{ n }}</p>", []int{1}},
		{"an expression over lines", "<p [x]=\"a ||\n  save()\">", []int{2}},
		{"after this", `<p>{{ this.save() }}</p>`, []int{1}},
		{"in a ternary", `<p>{{ ok ? save : other }}</p>`, []int{1}},
		{"a pipe's argument", `<p>{{ when | date: save }}</p>`, []int{1}},

		{"plain text", "<p>save</p>", nil},
		{"a plain attribute", `<p class="save">`, nil},
		{"an attribute's name", `<app-x [save]="x" (save)="y()">`, nil},
		{"a property of another value", `<p>{{ form.save() }} {{ form?.save }}</p>`, nil},
		{"a pipe", `<p>{{ x | save }}</p>`, nil},
		{"an object key", `<p [ngClass]="{ save: ok }">`, nil},
		{"a microsyntax key", `<p *ngFor="let x of xs; trackBy: save">`, []int{1}},
		{"a string in an expression", `<p (click)="go('save')">`, nil},
		{"a string with an escaped quote", `<p (click)="go('it\'s save')">`, nil},
		{"after a string with an escaped quote", `@if (x === 'a\')' || save()) {}`, []int{1}},
		{"another name", `<p>{{ saved() + save_all }}</p>`, nil},
		{"a template reference variable", "<input #save>\n<p>{{ save.value }}</p>\n<p>{{ save() }}</p>", nil},
		{"a let variable", `<p *ngFor="let save of xs">{{ save }}</p>`, nil},
		{"an as variable", `@if (user$ | async; as save) {}`, nil},
		{"a for block variable", "@for (save of xs; track save) {}", nil},
		{"a let block of the name", "@let save = 1;", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, templateRefs(tt.text, "save"))
		})
	}
}

// Names may hold letters outside ASCII: save is not savé or ésave, and a
// local or @let named café is told as one.
func TestTemplateRefs_NonASCIINames(t *testing.T) {
	assert.Nil(t, templateRefs(`<p>{{ savé() + ésave() }}</p>`, "save"))
	assert.Equal(t, []int{1}, templateRefs(`<p>{{ café() }}</p>`, "café"))
	assert.Equal(t, []int{2}, templateRefs("@let déjà = 1;\n@let x = café();", "café"))
	assert.Equal(t, []int{2}, templateRefs("<input #café>\n<p>{{ caf() }}</p>", "caf"), "#café isn't a local caf")
	assert.Nil(t, templateRefs("<input #café>\n<p>{{ café() }}</p>", "café"))
	assert.Nil(t, templateRefs(`<p>{{ caf·e() }}</p>`, "caf"))
}

func TestTemplateRefs_DollarNames(t *testing.T) {
	assert.Equal(t, []int{1}, templateRefs(`<p *ngIf="items$ | async as items">`, "items$"))
	assert.Nil(t, templateRefs(`<p *ngIf="items$ | async">`, "items"))
}

// A component's template calls its methods: the template file, or the
// inline template, is a caller of the method it names.
func TestRelated_TemplateCallers(t *testing.T) {
	const componentTS = "import { Component } from '@angular/core';\n\n" +
		"@Component({\n  selector: 'app-x',\n  templateUrl: './x.component.html',\n})\n" + // 3-6
		"export class XComponent {\n" + // 7
		"  save() {\n    return 1;\n  }\n\n" + // 8-11
		"  get title() {\n    return 'x';\n  }\n" + // 12-14
		"}\n"
	const inlineTS = "import { Component } from '@angular/core';\n\n" +
		"@Component({\n  selector: 'app-y',\n  template: `\n    <button (click)=\"save()\">Save</button>\n  `,\n})\n" + // 3-8
		"export class YComponent {\n" + // 9
		"  save() {\n    return 1;\n  }\n" + // 10-12
		"}\n"
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		also   string // a file whose first line the diff adds too
		want   []string
	}{
		{
			name: "a method called from the template file",
			repo: fakeRepo{
				"src/x.component.ts":   componentTS,
				"src/x.component.html": "<h1>{{ title }}</h1>\n<button (click)=\"save()\">Save</button>\n",
			},
			file: "src/x.component.ts", change: "return 1",
			want: []string{"src/x.component.html:1-2 XComponent template calls save"},
		},
		{
			name: "a getter read by the template file",
			repo: fakeRepo{
				"src/x.component.ts":   componentTS,
				"src/x.component.html": "<h1>{{ title }}</h1>\n<button (click)=\"save()\">Save</button>\n",
			},
			file: "src/x.component.ts", change: "return 'x'",
			want: []string{"src/x.component.html:1-2 XComponent template calls title"},
		},
		{
			name: "shown with the component's other callers",
			repo: fakeRepo{
				"src/x.component.ts":   componentTS,
				"src/x.component.html": "<button (click)=\"save()\">Save</button>\n",
				"src/page.ts":          "import { XComponent } from './x.component';\n\nexport function page(x: XComponent) {\n  return x.save();\n}\n",
			},
			file: "src/x.component.ts", change: "return 1",
			want: []string{"src/x.component.html:1-1 XComponent template calls save", "src/page.ts:3-5 page calls save"},
		},
		{
			name: "a template that doesn't name it",
			repo: fakeRepo{
				"src/x.component.ts":   componentTS,
				"src/x.component.html": "<p>save</p>\n<p>{{ form.save() }}</p>\n",
			},
			file: "src/x.component.ts", change: "return 1",
		},
		{
			name: "a template in the diff",
			repo: fakeRepo{
				"src/x.component.ts":   componentTS,
				"src/x.component.html": "<button (click)=\"save()\">Save</button>\n",
			},
			file: "src/x.component.ts", change: "return 1", also: "src/x.component.html",
		},
		{
			name: "an inline template",
			repo: fakeRepo{"src/y.component.ts": inlineTS},
			file: "src/y.component.ts", change: "return 1",
			want: []string{"src/y.component.ts:5-7 YComponent template calls save"},
		},
		{
			name: "a setter: the template reads the getter",
			repo: fakeRepo{
				"src/z.component.ts": "import { Component } from '@angular/core';\n\n@Component({ templateUrl: './z.component.html' })\nexport class ZComponent {\n" +
					"  get max() {\n    return this._max;\n  }\n\n  set max(v: number) {\n    this._max = v + 1;\n  }\n}\n",
				"src/z.component.html": "<p [disabled]=\"max === 1\"></p>\n",
			},
			file: "src/z.component.ts", change: "v + 1",
		},
		{
			name: "not a component",
			repo: fakeRepo{
				"src/x.service.ts":   "export class XService {\n  save() {\n    return 1;\n  }\n}\n",
				"src/x.service.html": "<button (click)=\"save()\">Save</button>\n",
			},
			file: "src/x.service.ts", change: "return 1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := maps.Clone(tt.repo)
			line := lineOf(t, repo[tt.file], tt.change)
			diff := addDiff(repo, tt.file, line, line)
			if tt.also != "" {
				diff += addDiff(repo, tt.also, 1, 1)
			}
			got := findRelated(t, repo, diff, RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}
