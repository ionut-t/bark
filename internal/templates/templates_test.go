package templates

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/rhysd/actionlint"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

func TestActionRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version string
		want    string
	}{
		{"v2.35.0", "v2.35.0"},
		{"v3.0.1", "v3.0.1"},
		// Anything that isn't a release tag follows the major version.
		{"dev", "v2"},
		{"dev-abc1234", "v2"},
		{"", "v2"},
		{"v2.35.0-0.20261121120000-abcdef123456", "v2"},
		{"v2.35.0+dirty", "v2"},
		{"2.35.0", "v2"},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, actionRef(tt.version))
		})
	}
}

func TestActionTemplatesArePinned(t *testing.T) {
	t.Parallel()

	uses := regexp.MustCompile(`uses: ionut-t/bark/\.github/actions/[a-z-]+@(\S+)`)
	templates := map[string]string{
		"review":         renderAction(defaultReviewActionTemplate, "v2.35.0"),
		"pr-description": renderAction(defaultPRDescriptionActionTemplate, "v2.35.0"),
		"combined":       renderAction(defaultCombinedActionTemplate, "v2.35.0"),
	}
	for name, tmpl := range templates {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refs := uses.FindAllStringSubmatch(tmpl, -1)
			if assert.NotEmpty(t, refs, "no bark action in the template") {
				for _, m := range refs {
					assert.Equal(t, "v2.35.0", m[1])
				}
			}
			assert.NotContains(t, tmpl, "{{ACTION_REF}}")
			// The action installs the release it comes from; a
			// bark-version here would let the two drift apart.
			assert.NotContains(t, tmpl, "bark-version")
		})
	}
}

func TestDefaultActionTemplatesUseThisVersion(t *testing.T) {
	t.Parallel()

	// Tests build without release ldflags, so the version isn't a tag.
	assert.Contains(t, GetDefaultReviewActionTemplate(), "bark-review@v2\n")
	assert.Contains(t, GetDefaultPRDescriptionActionTemplate(), "bark-pr-description@v2\n")
	assert.Contains(t, GetDefaultCombinedActionTemplate(), "bark-review@v2\n")
}

func TestDefaultInstructionsAreEmbedded(t *testing.T) {
	assert.NotEmpty(t, GetDefaultCommitInstructions())
	assert.Equal(t, defaultCommitInstructions, GetDefaultCommitInstructions())
	assert.NotEmpty(t, GetDefaultPRInstructions())
	assert.Equal(t, defaultPRInstructions, GetDefaultPRInstructions())
}

// The review action resolves the threads of fixed findings by default
// (inline-comments on, resolve-fixed on), and GitHub refuses that to a
// token without contents: write. Jobs that only describe the PR keep
// contents: read.
func TestActionTemplatePermissions(t *testing.T) {
	t.Parallel()

	type workflow struct {
		Jobs map[string]struct {
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Uses string `yaml:"uses"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}

	// Each job's bark action and the contents permission it needs.
	type job struct{ action, contents string }
	review := job{"bark-review", "write"}
	describe := job{"bark-pr-description", "read"}

	tests := []struct {
		name string
		tmpl string
		jobs map[string]job
	}{
		{"review", GetDefaultReviewActionTemplate(), map[string]job{"review": review}},
		{"pr-description", GetDefaultPRDescriptionActionTemplate(), map[string]job{"pr-description": describe}},
		{"combined", GetDefaultCombinedActionTemplate(), map[string]job{"pr-description": describe, "review": review}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var wf workflow
			require.NoError(t, yaml.Unmarshal([]byte(tt.tmpl), &wf))
			assert.ElementsMatch(t, slices.Collect(maps.Keys(tt.jobs)), slices.Collect(maps.Keys(wf.Jobs)))
			for name, want := range tt.jobs {
				got, ok := wf.Jobs[name]
				if !assert.True(t, ok, "job %s missing", name) {
					continue
				}
				var actions []string
				for _, step := range got.Steps {
					if strings.Contains(step.Uses, "ionut-t/bark/") {
						actions = append(actions, step.Uses)
					}
				}
				if assert.Len(t, actions, 1, "job %s: bark actions", name) {
					assert.Contains(t, actions[0], "/"+want.action+"@", "job %s", name)
				}
				assert.Equal(t, want.contents, got.Permissions["contents"], "job %s: contents", name)
				assert.Equal(t, "write", got.Permissions["pull-requests"], "job %s: pull-requests", name)
			}
		})
	}
}

// Only two labels start a review: "bark: review" and "bark: full review".
//
// The conditions are parsed with actionlint's parser and evaluated by
// evalNode, which models only what the templates use. So this doesn't prove
// that GitHub evaluates them the same way, or that the label is really
// removed: only a run on a real pull request does.
func TestActionTemplateTriggers(t *testing.T) {
	t.Parallel()

	const (
		review   = "review"
		describe = "pr-description"
	)

	type event struct {
		name          string
		action, label string
		describeFails bool
	}

	opened := event{name: "opened", action: "opened"}
	openedDescribeFails := event{name: "opened, description fails", action: "opened", describeFails: true}
	synchronize := event{name: "synchronize", action: "synchronize"}
	reopened := event{name: "reopened", action: "reopened"}

	labeled := func(label string) event {
		return event{name: "labeled " + label, action: "labeled", label: label}
	}

	events := []event{
		opened,
		openedDescribeFails,
		synchronize,
		reopened,
		labeled("bark: review"),
		labeled("bark: full review"),
		labeled("bark: describe"),
		labeled("bark: as Yoda"),
		labeled("Reviewed by Yoda"),
		labeled("bug"),
	}

	// The jobs each event runs; an event that isn't listed runs none.
	tests := []struct {
		name string
		tmpl string
		want map[string][]string
	}{
		{
			name: "review",
			tmpl: GetDefaultReviewActionTemplate(),
			want: map[string][]string{
				opened.name:                 {review},
				openedDescribeFails.name:    {review},
				synchronize.name:            {review},
				reopened.name:               {review},
				"labeled bark: review":      {review},
				"labeled bark: full review": {review},
			},
		},
		{
			name: "pr-description",
			tmpl: GetDefaultPRDescriptionActionTemplate(),
			want: map[string][]string{
				opened.name:              {describe},
				openedDescribeFails.name: {describe},
				"labeled bark: describe": {describe},
			},
		},
		{
			name: "combined",
			tmpl: GetDefaultCombinedActionTemplate(),
			want: map[string][]string{
				opened.name:                 {describe, review},
				openedDescribeFails.name:    {describe},
				synchronize.name:            {review},
				reopened.name:               {review},
				"labeled bark: review":      {review},
				"labeled bark: full review": {review},
				"labeled bark: describe":    {describe},
			},
		},
	}
	for _, tt := range tests {
		for _, ev := range events {
			t.Run(tt.name+"/"+ev.name, func(t *testing.T) {
				t.Parallel()

				var wf triggerWorkflow
				require.NoError(t, yaml.Unmarshal([]byte(tt.tmpl), &wf))

				payload := map[string]any{"action": ev.action}
				if ev.label != "" {
					payload["label"] = map[string]any{"name": ev.label}
				}

				needs := map[string]any{}
				vars := map[string]any{
					"github": map[string]any{"event": payload},
					"needs":  needs,
				}

				var ran []string
				// The description job first: the review can need its result.
				for _, name := range []string{describe, review} {
					job, ok := wf.Jobs[name]
					if !ok || !slices.Contains(wf.On.PullRequest.Types, ev.action) {
						continue
					}

					needsMet := true
					if job.Needs != "" {
						result := needs[job.Needs].(map[string]any)["result"]
						needsMet = result == "success"
					}

					result := "skipped"
					if evalIf(t, job.If, vars, needsMet) {
						ran = append(ran, name)
						result = "success"
						if name == describe && ev.describeFails {
							result = "failure"
						}
					}
					needs[name] = map[string]any{"result": result}
				}
				assert.Equal(t, tt.want[ev.name], ran)

				for _, name := range ran {
					steps := wf.Jobs[name].Steps
					require.Len(t, steps, 2, "%s: the action, then the label's removal", name)

					if name == review {
						assert.Equal(t, ev.label == "bark: full review", evalValue(t, steps[0].With["full-review"], vars))
					}

					// Removed even after a failure, so adding it again retries.
					remove := steps[1]
					assert.Contains(t, remove.Run, `--remove-label "$LABEL"`)
					for _, passed := range []bool{true, false} {
						assert.Equal(t, ev.action == "labeled", evalIf(t, remove.If, vars, passed))
					}
					if ev.action == "labeled" {
						assert.Equal(t, ev.label, evalValue(t, remove.Env["LABEL"], vars))
					}
				}
			})
		}
	}
}

// A label that can't be removed doesn't fail the job, but the run says so:
// until someone removes it, adding it again does nothing.
func TestActionTemplateLabelRemoval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the step's script and the fake gh need bash")
	}
	t.Parallel()

	templates := map[string]string{
		"review":         GetDefaultReviewActionTemplate(),
		"pr-description": GetDefaultPRDescriptionActionTemplate(),
		"combined":       GetDefaultCombinedActionTemplate(),
	}
	for name, tmpl := range templates {
		var wf triggerWorkflow
		require.NoError(t, yaml.Unmarshal([]byte(tmpl), &wf))

		for jobName, job := range wf.Jobs {
			for _, status := range []string{"0", "1"} {
				t.Run(name+"/"+jobName+"/gh exits "+status, func(t *testing.T) {
					t.Parallel()

					bin := t.TempDir()
					argsFile := filepath.Join(bin, "args")
					gh := "#!/usr/bin/env bash\nprintf '%s\\n' \"$@\" > \"$GH_ARGS\"\nexit " + status + "\n"
					require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755))

					// -e, as GitHub runs a step's script.
					cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", job.Steps[len(job.Steps)-1].Run)
					cmd.Env = append(os.Environ(),
						"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
						"GH_ARGS="+argsFile,
						"LABEL=bark: review",
						"PR_NUMBER=1",
						"REPO=owner/repo",
					)
					out, err := cmd.Output()
					require.NoError(t, err)

					args, err := os.ReadFile(argsFile)
					require.NoError(t, err)
					assert.Equal(t, []string{
						"pr", "edit", "1",
						"--repo", "owner/repo",
						"--remove-label", "bark: review",
					}, strings.Split(strings.TrimSpace(string(args)), "\n"))

					want := ""
					if status == "1" {
						want = "::warning::Couldn't remove the \"bark: review\" label. Remove it by hand before adding it again.\n"
					}
					assert.Equal(t, want, string(out))
				})
			}
		}
	}
}

// triggerWorkflow is the part of a workflow that decides what an event runs.
type triggerWorkflow struct {
	On struct {
		PullRequest struct {
			Types []string `yaml:"types"`
		} `yaml:"pull_request"`
	} `yaml:"on"`
	Jobs map[string]struct {
		Needs string `yaml:"needs"`
		If    string `yaml:"if"`
		Steps []struct {
			If   string            `yaml:"if"`
			With map[string]string `yaml:"with"`
			Env  map[string]string `yaml:"env"`
			Run  string            `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// evalIf evaluates a job's or step's if. As on GitHub, one that doesn't call
// always() also needs what came before it to have succeeded.
func evalIf(t *testing.T, cond string, vars map[string]any, succeeded bool) bool {
	t.Helper()

	if cond == "" {
		return succeeded
	}

	expr := parseExpr(t, cond)

	always := false
	actionlint.VisitExprNode(expr, func(node, _ actionlint.ExprNode, _ bool) {
		if call, ok := node.(*actionlint.FuncCallNode); ok && call.Callee == "always" {
			always = true
		}
	})

	return evalBool(t, expr, vars) && (always || succeeded)
}

// evalValue evaluates a value that is one ${{ }} expression.
func evalValue(t *testing.T, value string, vars map[string]any) any {
	t.Helper()

	expr, opened := strings.CutPrefix(value, "${{")
	expr, closed := strings.CutSuffix(expr, "}}")
	require.True(t, opened && closed, "%q isn't one expression", value)

	return evalNode(t, parseExpr(t, expr), vars)
}

func parseExpr(t *testing.T, expr string) actionlint.ExprNode {
	t.Helper()

	// The lexer reads up to the }} that ends an expression.
	node, err := actionlint.NewExprParser().Parse(actionlint.NewExprLexer(expr + "}}"))
	if err != nil {
		require.FailNow(t, "invalid expression", "%s: %s", expr, err.Message)
	}

	return node
}

func evalBool(t *testing.T, node actionlint.ExprNode, vars map[string]any) bool {
	t.Helper()

	value, ok := evalNode(t, node, vars).(bool)
	require.True(t, ok, "not a boolean: %T", node)

	return value
}

// evalNode evaluates the part of GitHub's expression language the templates
// use: contexts, strings, ==, !=, &&, || on booleans, and always(). It fails
// the test on anything else, rather than guess what GitHub does.
func evalNode(t *testing.T, node actionlint.ExprNode, vars map[string]any) any {
	t.Helper()

	switch n := node.(type) {
	case *actionlint.StringNode:
		return n.Value

	case *actionlint.VariableNode:
		require.Contains(t, vars, n.Name, "unknown context")
		return vars[n.Name]

	case *actionlint.ObjectDerefNode:
		// A property of something missing is null, as on GitHub.
		object, _ := evalNode(t, n.Receiver, vars).(map[string]any)
		return object[n.Property]

	case *actionlint.FuncCallNode:
		require.Equal(t, "always", n.Callee, "unsupported function")
		return true

	case *actionlint.LogicalOpNode:
		left, right := evalBool(t, n.Left, vars), evalBool(t, n.Right, vars)
		if n.Kind == actionlint.LogicalOpNodeKindAnd {
			return left && right
		}
		return left || right

	case *actionlint.CompareOpNode:
		equal := equalStrings(t, evalNode(t, n.Left, vars), evalNode(t, n.Right, vars))
		switch n.Kind {
		case actionlint.CompareOpNodeKindEq:
			return equal
		case actionlint.CompareOpNodeKindNotEq:
			return !equal
		}
	}

	require.FailNow(t, "unsupported expression", "%T", node)
	return nil
}

// equalStrings compares a context's value, null when it's missing, with a
// non-empty string. GitHub ignores case.
func equalStrings(t *testing.T, left, right any) bool {
	t.Helper()

	want, ok := right.(string)
	require.True(t, ok && want != "", "the right side isn't a non-empty string: %v", right)

	if left == nil {
		return false
	}

	got, ok := left.(string)
	require.True(t, ok, "the left side isn't a string: %v", left)

	return strings.EqualFold(got, want)
}
