package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/templates"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// step is the part of an action or workflow step these tests read.
type step struct {
	Name string         `yaml:"name"`
	ID   string         `yaml:"id"`
	If   string         `yaml:"if"`
	Uses string         `yaml:"uses"`
	With map[string]any `yaml:"with"`
	Env  map[string]any `yaml:"env"`
	Run  string         `yaml:"run"`
}

// compositeAction is the part of an action.yaml these tests read.
type compositeAction struct {
	Runs struct {
		Steps []step `yaml:"steps"`
	} `yaml:"runs"`
}

// workflow is the part of a workflow file these tests read.
type workflow struct {
	Jobs map[string]struct {
		Steps []step `yaml:"steps"`
	} `yaml:"jobs"`
}

// TestActionScriptsHaveNoExpressions checks that no run script in the
// published composite actions contains a ${{ }} expression. GitHub pastes
// an expression's value into the script before the shell runs it, so an
// input holding a quote breaks the step and one holding $(...) runs as a
// command. Values reach scripts through env: instead.
func TestActionScriptsHaveNoExpressions(t *testing.T) {
	files, err := filepath.Glob(".github/actions/*/action.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)

	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(file)
			require.NoError(t, err)

			var action compositeAction
			require.NoError(t, yaml.Unmarshal(data, &action))
			require.NotEmpty(t, action.Runs.Steps)

			for _, step := range action.Runs.Steps {
				for i, line := range strings.Split(step.Run, "\n") {
					assert.NotContains(t, line, "${{", "step %q, script line %d", step.Name, i+1)
				}
			}
		})
	}
}

// scriptSteps returns the steps with a run script in the published
// composite actions and this repo's workflows, keyed by file.
func scriptSteps(t *testing.T) map[string][]step {
	t.Helper()

	actions, err := filepath.Glob(".github/actions/*/action.yaml")
	require.NoError(t, err)
	workflows, err := filepath.Glob(".github/workflows/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, actions)
	require.NotEmpty(t, workflows)

	steps := map[string][]step{}
	for _, file := range actions {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		var action compositeAction
		require.NoError(t, yaml.Unmarshal(data, &action))
		steps[file] = action.Runs.Steps
	}
	for _, file := range workflows {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		var wf workflow
		require.NoError(t, yaml.Unmarshal(data, &wf))
		for _, job := range wf.Jobs {
			steps[file] = append(steps[file], job.Steps...)
		}
	}
	return steps
}

// ghAPICall matches a gh api command up to the end of its line, after
// backslash-continued lines are joined. It runs past pipes, since a --jq
// filter can contain one.
var ghAPICall = regexp.MustCompile(`gh api [^\n]*`)

// TestScriptsPaginateGHAPIReads checks that every gh api read (a call
// without -X) in the actions and workflows passes --paginate. Without it,
// gh returns only the first page (30 items), so the lookup for Bark's
// earlier review comment misses it on a busy PR and a duplicate is posted.
func TestScriptsPaginateGHAPIReads(t *testing.T) {
	reads := 0
	for file, steps := range scriptSteps(t) {
		for _, s := range steps {
			script := strings.ReplaceAll(s.Run, "\\\n", " ")
			for _, call := range ghAPICall.FindAllString(script, -1) {
				if strings.Contains(call, " -X ") || strings.Contains(call, " --method ") {
					continue
				}
				reads++
				assert.Contains(t, call, "--paginate", "%s, step %q", file, s.Name)
			}
		}
	}
	// Guards against the pattern silently matching nothing.
	assert.Positive(t, reads)
}

// TestReviewActionFailsOnFindingsLast checks that with fail-on, the review
// action still posts the review comment and label before failing: bark's
// exit status 3 (findings at or above fail-on) mustn't stop the run step
// under bash -e, and a final step fails the job instead.
func TestReviewActionFailsOnFindingsLast(t *testing.T) {
	data, err := os.ReadFile(".github/actions/bark-review/action.yaml")
	require.NoError(t, err)

	var action struct {
		Inputs          map[string]any `yaml:"inputs"`
		compositeAction `yaml:",inline"`
	}
	require.NoError(t, yaml.Unmarshal(data, &action))
	assert.Contains(t, action.Inputs, "fail-on")

	steps := action.Runs.Steps
	var run *step
	for i := range steps {
		if steps[i].Name == "Run bark review" {
			run = &steps[i]
		}
	}
	require.NotNil(t, run)
	assert.NotEmpty(t, run.ID, "later steps read the run step's status output")
	assert.Contains(t, run.Run, `--fail-on "$BARK_FAIL_ON"`)
	assert.Contains(t, run.Run, "|| STATUS=$?", "a non-zero exit mustn't end the step under bash -e")
	assert.Contains(t, run.Run, `"status=$STATUS" >> "$GITHUB_OUTPUT"`)

	last := steps[len(steps)-1]
	assert.Contains(t, last.If, "steps."+run.ID+".outputs.status == '3'", "the failing step comes after posting and labelling")
	assert.Contains(t, last.Run, "exit 1")
}

// TestApprovePassedOnlyWithInlineComments checks that the review action and
// Bark's own workflow pass --approve, and --approve-below with it, only when
// the review is posted with inline comments, which --approve needs.
func TestApprovePassedOnlyWithInlineComments(t *testing.T) {
	data, err := os.ReadFile(".github/actions/bark-review/action.yaml")
	require.NoError(t, err)
	var action struct {
		Inputs          map[string]any `yaml:"inputs"`
		compositeAction `yaml:",inline"`
	}
	require.NoError(t, yaml.Unmarshal(data, &action))
	assert.Contains(t, action.Inputs, "approve")
	assert.Contains(t, action.Inputs, "approve-below")

	data, err = os.ReadFile(".github/workflows/bark.yaml")
	require.NoError(t, err)
	var wf workflow
	require.NoError(t, yaml.Unmarshal(data, &wf))

	scripts := map[string][]step{"action": action.Runs.Steps, "workflow": wf.Jobs["review"].Steps}
	for name, steps := range scripts {
		var run string
		for _, s := range steps {
			if s.Name == "Run bark review" {
				run = s.Run
			}
		}
		require.NotEmpty(t, run, name)
		i := strings.Index(run, "ARGS+=(--approve)")
		require.Positive(t, i, name)
		assert.Contains(t, run[:i], `"$BARK_INLINE_COMMENTS"`, "%s: --approve only with inline comments", name)
		assert.Contains(t, run[i:], `ARGS+=(--approve-below "$BARK_APPROVE_BELOW")`, "%s: --approve-below only with --approve", name)
	}
}

// TestProviderForModel checks the script the actions and Bark's workflow
// use to pick the API key variable: an explicit provider wins, otherwise
// the model name decides as Bark's own inference does, and a name that
// says nothing prints nothing, so the step fails asking for the provider.
func TestProviderForModel(t *testing.T) {
	tests := []struct {
		provider string
		model    string
		want     string
	}{
		{provider: "OpenAI", model: "claude-sonnet-4-5", want: "openai"},
		{provider: " anthropic ", model: "", want: "anthropic"},
		{provider: "open ai", model: "gpt-5.4-mini", want: "open ai"},
		{provider: "-n", model: "gpt-5.4-mini", want: "-n"},
		{provider: "-e", model: "gpt-5.4-mini", want: "-e"},
		{model: "  gpt-5.4-mini  ", want: "openai"},
		{model: "ge mini-2.5-pro", want: ""},
		{provider: "openai\nextra", model: "gpt-5.4-mini", want: "openai\nextra"},
		{provider: "\nanthropic\n", model: "gpt-5.4-mini", want: "anthropic"},
		{model: "\n gpt-5.4-mini\n", want: "openai"},
		{model: "gpt-5.4\nmini", want: ""},
		{model: "claude-sonnet-4-5", want: "anthropic"},
		{model: "Claude-Opus-4-1", want: "anthropic"},
		{model: "gemini-2.5-pro", want: "gemini"},
		{model: "models/gemini-2.5-flash", want: "gemini"},
		{model: "gpt-5.4-mini", want: "openai"},
		{model: "chatgpt-4o-latest", want: "openai"},
		{model: "codex-mini-latest", want: "openai"},
		{model: "o3-mini", want: "openai"},
		{model: "o1", want: "openai"},
		{model: "ft:gpt-4o-mini:org::id", want: "openai"},
		{model: "gpt-oss-120b", want: ""},
		{model: "gpt-oss:20b", want: ""},
		{model: "llama3.1", want: ""},
		{model: "omni-model", want: ""},
		{model: "", want: ""},

		// OpenRouter slugs and suffixes.
		{provider: "OpenRouter", model: "gpt-5.4-mini", want: "openrouter"},
		{model: "qwen/qwen3-coder", want: "openrouter"},
		{model: "deepseek/deepseek-v4.1-flash", want: "openrouter"},
		{model: "z-ai/glm-5.3-flash", want: "openrouter"},
		{model: "01-ai/yi-large", want: "openrouter"},
		{model: "openai/gpt-6.2-sol", want: "openrouter"},
		{model: "openrouter/auto", want: "openrouter"},
		{model: "qwen/qwen3-coder:free", want: "openrouter"},
		{model: "openai/gpt-6.2-sol:floor", want: "openrouter"},
		{model: "deepseek/deepseek-v4.1-flash:nitro", want: "openrouter"},
		{model: "qwen/qwen3-coder:free:nitro", want: "openrouter"},
		{model: "z-ai/glm-5.3:tee", want: "openrouter"},
		{model: "~anthropic/claude-opus-latest", want: "openrouter"},
		{model: "~z-ai/glm-latest:tee", want: "openrouter"},
		{model: "  Qwen/Qwen3-Coder:FREE  ", want: "openrouter"},

		// Excluded / malformed OpenRouter-like names.
		{model: "user/llama3:8b", want: ""},
		{model: "user/llama3:latest", want: ""},
		{model: "hf.co/org/model", want: ""},
		{model: "hf.co/model", want: ""},
		{model: "./local-model", want: ""},
		{model: "../local-model", want: ""},
		{model: "localhost:5000/model", want: ""},
		{model: "models/foo", want: ""},
		{model: "models/a/b", want: ""},
		{model: "models/gemini-2.5-pro:foo", want: ""},
		{model: "models/gemini-2.5-pro/bar", want: ""},
		{model: "~/x", want: ""},
		{model: "~~a/b", want: ""},
		{model: "~a", want: ""},
		{model: "a~b/c", want: ""},
		{model: "a/~b", want: ""},
		{model: "~a/b:8b", want: ""},
		{model: "~a/b/c", want: ""},
		{model: "/foo", want: ""},
		{model: "foo/", want: ""},
		{model: "qwen/qwen3-coder:", want: ""},
		{model: "qwen/qwen3-coder:free:", want: ""},
		{model: "qwen/qwen3-coder::free", want: ""},
		{model: "qwen/:free", want: ""},
		{model: "qwen/.", want: ""},
		{model: "qwen/..", want: ""},
		{model: "qwen/???", want: ""},
		{model: "qwen/---", want: ""},
		{model: "qwen/...", want: ""},
		{model: "qwen/foo?bar", want: ""},
		{model: "qwen/qwen3 coder", want: ""},
		{model: "qwen/qwen\u00a0coder", want: ""},
		{model: "claude-\u00a0sonnet", want: ""},
		{model: "models/gemini-\u00a0pro", want: ""},
		{model: "gpt-registry/acme/code", want: ""},
		{model: "claude-org/repo/model", want: ""},
		{model: "gemini-hub/team/model", want: ""},
		{model: "qwen/\u212aoder", want: ""},
		{model: "claude-\x1bsonnet", want: ""},
		{model: "qwen/qwen\x1bcoder", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.provider+"/"+tt.model, func(t *testing.T) {
			cmd := exec.Command("bash", ".github/actions/provider-for-model.sh")
			cmd.Env = append(os.Environ(), "BARK_PROVIDER="+tt.provider, "BARK_MODEL="+tt.model)
			out, err := cmd.Output()
			require.NoError(t, err)
			assert.Equal(t, tt.want, strings.TrimSpace(string(out)))
		})
	}
}

// TestProviderInferredFromModel checks that each step that runs Bark with
// the API key, in the actions and Bark's workflow, trims the model once and
// fails when it's empty, picks the provider with provider-for-model.sh
// (TestProviderPickedInSteps runs that part), logs the provider picked and
// always passes --model. The steps are named, so one that goes
// missing fails the test, and any other step handed the API key must be
// added here. It also checks that the actions' provider input is optional.
func TestProviderInferredFromModel(t *testing.T) {
	want := map[string][]string{
		".github/actions/bark-review/action.yaml":         {"Run bark review"},
		".github/actions/bark-pr-description/action.yaml": {"Generate PR description"},
		".github/workflows/bark.yaml":                     {"Generate PR description", "Run bark review"},
	}

	all := scriptSteps(t)
	for file, steps := range all {
		for _, s := range steps {
			if strings.Contains(s.Run, "$BARK_API_KEY") {
				assert.Contains(t, want[file], s.Name, "%s: step %q gets the API key but isn't checked here", file, s.Name)
			}
		}
	}

	for file, names := range want {
		for _, name := range names {
			var run string
			found := 0
			for _, s := range all[file] {
				if s.Name == name {
					run = s.Run
					found++
				}
			}
			require.Equal(t, 1, found, "%s: step %q", file, name)

			trim := strings.Index(run, `BARK_MODEL=${BARK_MODEL#"${BARK_MODEL%%[![:space:]]*}"}`)
			check := strings.Index(run, `case "$BARK_MODEL" in`)
			pick := strings.Index(run, "PROVIDER=$(bash ")
			require.GreaterOrEqual(t, trim, 0, "%s, step %q: the model isn't trimmed", file, name)
			require.Greater(t, check, trim, "%s, step %q: the model is checked after the trim", file, name)
			require.Greater(t, pick, check, "%s, step %q: the provider is picked after the model is checked", file, name)

			assert.Regexp(t, `PROVIDER=\$\(bash [^)]*provider-for-model\.sh"?\)`, run, "%s, step %q", file, name)
			assert.Contains(t, run, `echo "Provider: $PROVIDER, model: $BARK_MODEL"`, "%s, step %q: the log names the provider picked", file, name)
			assert.NotContains(t, run, `[ -n "$BARK_MODEL" ]`, "%s, step %q: --model is always passed", file, name)
			assert.Contains(t, run, `--model "$BARK_MODEL"`, "%s, step %q", file, name)
		}
	}

	actions, err := filepath.Glob(".github/actions/*/action.yaml")
	require.NoError(t, err)
	for _, file := range actions {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		var action struct {
			Inputs map[string]struct {
				Required bool `yaml:"required"`
			} `yaml:"inputs"`
		}
		require.NoError(t, yaml.Unmarshal(data, &action))
		if input, ok := action.Inputs["provider"]; ok {
			assert.False(t, input.Required, file)
		}
	}
}

// TestProviderPickedInSteps runs the provider lines of each step that runs
// Bark, from picking the provider to logging it: a model whose name says
// nothing, with no provider set, fails asking for the provider; an explicit
// provider that isn't supported fails as unknown; and a known one is
// logged, winning over the provider the model's name says.
func TestProviderPickedInSteps(t *testing.T) {
	steps := map[string]string{
		".github/actions/bark-review/action.yaml":         "Run bark review",
		".github/actions/bark-pr-description/action.yaml": "Generate PR description",
	}
	repo, err := os.Getwd()
	require.NoError(t, err)

	// actionPath is the GITHUB_ACTION_PATH GitHub sets for the step: the
	// action's own folder, and none for a workflow step, which runs the
	// script from the repo root.
	type stepScript struct {
		run        string
		actionPath string
	}
	scripts := map[string]stepScript{}
	all := scriptSteps(t)
	for file, name := range steps {
		for _, s := range all[file] {
			if s.Name == name {
				scripts[file] = stepScript{run: s.Run, actionPath: filepath.Join(repo, filepath.Dir(file))}
			}
		}
	}
	for _, s := range all[".github/workflows/bark.yaml"] {
		if strings.Contains(s.Run, "$BARK_API_KEY") {
			scripts[".github/workflows/bark.yaml: "+s.Name] = stepScript{run: s.Run}
		}
	}
	require.Len(t, scripts, 4)

	tests := []struct {
		provider   string
		model      string
		wantErr    string
		wantStdout string
	}{
		{model: "llama3.1", wantErr: "can't tell the provider from the model name 'llama3.1'"},
		{provider: "-n", model: "llama3.1", wantErr: "unknown provider '-n'"},
		{provider: "ollama", model: "llama3.1", wantErr: "provider 'ollama' needs more than an API key"},
		{model: "gpt-5.4-mini", wantStdout: "Provider: openai, model: gpt-5.4-mini\n"},
		{provider: "Anthropic", model: "gpt-5.4-mini", wantStdout: "Provider: anthropic, model: gpt-5.4-mini\n"},
		{model: "qwen/qwen3-coder", wantStdout: "Provider: openrouter, model: qwen/qwen3-coder\n"},
		{model: "qwen/qwen3-coder:floor", wantStdout: "Provider: openrouter, model: qwen/qwen3-coder:floor\n"},
		{provider: "OpenRouter", model: "gpt-5.4-mini", wantStdout: "Provider: openrouter, model: gpt-5.4-mini\n"},
		{model: "user/llama3:8b", wantErr: "can't tell the provider from the model name 'user/llama3:8b'"},
	}
	for name, step := range scripts {
		run := step.run
		start := strings.Index(run, "PROVIDER=$(bash ")
		log := `echo "Provider: $PROVIDER, model: $BARK_MODEL"`
		end := strings.Index(run, log)
		require.True(t, start >= 0 && end > start, name)
		script := run[start : end+len(log)]
		assert.Contains(t, script, `export OPENROUTER_API_KEY="$BARK_API_KEY"`, name)

		for _, tt := range tests {
			t.Run(name+"/"+tt.provider+"/"+tt.model, func(t *testing.T) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Dir = repo
				env := []string{}
				for _, kv := range os.Environ() {
					if !strings.HasPrefix(kv, "GITHUB_ACTION_PATH=") {
						env = append(env, kv)
					}
				}
				env = append(env,
					"BARK_PROVIDER="+tt.provider,
					"BARK_MODEL="+tt.model,
					"BARK_API_KEY=test-key",
				)
				if step.actionPath != "" {
					env = append(env, "GITHUB_ACTION_PATH="+step.actionPath)
				}
				cmd.Env = env
				var stdout, stderr strings.Builder
				cmd.Stdout = &stdout
				cmd.Stderr = &stderr
				err := cmd.Run()
				if tt.wantErr != "" {
					assert.Error(t, err)
					assert.Contains(t, stderr.String(), tt.wantErr)
					return
				}
				require.NoError(t, err, stderr.String())
				assert.Equal(t, tt.wantStdout, stdout.String())
			})
		}
	}
}

// TestModelTrimmedOnce runs the model lines of each step that runs Bark:
// surrounding whitespace, newlines included, is trimmed before the provider
// is picked and --model is passed, and an empty or blank model, or one with
// whitespace inside, fails.
func TestModelTrimmedOnce(t *testing.T) {
	steps := map[string]string{
		".github/actions/bark-review/action.yaml":         "Run bark review",
		".github/actions/bark-pr-description/action.yaml": "Generate PR description",
	}
	scripts := map[string]string{}
	all := scriptSteps(t)
	for file, name := range steps {
		for _, s := range all[file] {
			if s.Name == name {
				scripts[file] = s.Run
			}
		}
	}
	for _, s := range all[".github/workflows/bark.yaml"] {
		if strings.Contains(s.Run, "$BARK_API_KEY") {
			scripts[".github/workflows/bark.yaml: "+s.Name] = s.Run
		}
	}
	require.Len(t, scripts, 4)

	tests := []struct {
		model   string
		want    string
		wantErr bool
	}{
		{model: "  gpt-5.4-mini\t", want: "gpt-5.4-mini"},
		{model: "\n\ngpt-5.4-mini\n", want: "gpt-5.4-mini"},
		{model: "gemini-3.8-flash", want: "gemini-3.8-flash"},
		{model: "", wantErr: true},
		{model: " \n ", wantErr: true},
		{model: "gpt-5.4\nmini", wantErr: true},
		{model: "ge mini-2.5-pro", wantErr: true},
	}
	for name, run := range scripts {
		start := strings.Index(run, "BARK_MODEL=${BARK_MODEL#")
		end := strings.Index(run, "PROVIDER=$(bash ")
		require.True(t, start >= 0 && end > start, name)
		script := run[start:end] + `printf '%s' "$BARK_MODEL"` + "\n"

		for _, tt := range tests {
			t.Run(name+"/"+tt.model, func(t *testing.T) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "BARK_MODEL="+tt.model)
				out, err := cmd.Output()
				if tt.wantErr {
					assert.Error(t, err)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tt.want, string(out))
			})
		}
	}
}

// TestWithContextPassedBothWays checks that the review action and Bark's
// own workflow pass the with-context setting to Bark either way. Context is
// on by default, so passing only --with-context when it's "true" leaves no
// way to turn it off; unset leaves Bark's default. The action's input
// defaults to true to match.
func TestWithContextPassedBothWays(t *testing.T) {
	data, err := os.ReadFile(".github/actions/bark-review/action.yaml")
	require.NoError(t, err)
	var action struct {
		Inputs map[string]struct {
			Default string `yaml:"default"`
		} `yaml:"inputs"`
		compositeAction `yaml:",inline"`
	}
	require.NoError(t, yaml.Unmarshal(data, &action))
	assert.Equal(t, "true", action.Inputs["with-context"].Default)

	data, err = os.ReadFile(".github/workflows/bark.yaml")
	require.NoError(t, err)
	var wf workflow
	require.NoError(t, yaml.Unmarshal(data, &wf))

	scripts := map[string][]step{"action": action.Runs.Steps, "workflow": wf.Jobs["review"].Steps}
	for name, steps := range scripts {
		var lines []string
		for _, s := range steps {
			if s.Name != "Run bark review" {
				continue
			}
			for line := range strings.SplitSeq(s.Run, "\n") {
				if strings.Contains(line, "$BARK_WITH_CONTEXT") {
					lines = append(lines, line)
				}
			}
		}
		require.NotEmpty(t, lines, name)
		script := "ARGS=()\n" + strings.Join(lines, "\n") + "\nprintf '%s\\n' \"${ARGS[@]}\"\n"

		tests := []struct {
			value string
			want  string
		}{
			{value: "", want: ""},
			{value: "true", want: "--with-context=true\n"},
			{value: "false", want: "--with-context=false\n"},
		}
		for _, tt := range tests {
			t.Run(name+"/"+tt.value, func(t *testing.T) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "BARK_WITH_CONTEXT="+tt.value)
				out, err := cmd.Output()
				require.NoError(t, err)
				assert.Equal(t, tt.want, strings.TrimLeft(string(out), "\n"))
			})
		}
	}
}

// TestMaxPromptTokensPassedWhenSet checks that both actions and both jobs of
// Bark's own workflow pass --max-prompt-tokens, and only when it's set: a
// pinned older Bark doesn't know the flag.
func TestMaxPromptTokensPassedWhenSet(t *testing.T) {
	steps := scriptSteps(t)

	for file, scripts := range map[string]int{
		".github/actions/bark-review/action.yaml":         1,
		".github/actions/bark-pr-description/action.yaml": 1,
		".github/workflows/bark.yaml":                     2,
	} {
		var lines []string
		for _, s := range steps[file] {
			for line := range strings.SplitSeq(s.Run, "\n") {
				if strings.Contains(line, "$BARK_MAX_PROMPT_TOKENS") {
					assert.Contains(t, s.Env, "BARK_MAX_PROMPT_TOKENS", "%s, step %q", file, s.Name)
					lines = append(lines, line)
				}
			}
		}
		require.Len(t, lines, scripts, file)

		for _, line := range lines {
			script := "ARGS=()\n" + line + "\necho \"${ARGS[*]}\"\n"
			for value, want := range map[string]string{
				"":      "",
				"0":     "--max-prompt-tokens 0",
				"50000": "--max-prompt-tokens 50000",
			} {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "BARK_MAX_PROMPT_TOKENS="+value)
				out, err := cmd.Output()
				require.NoError(t, err)
				assert.Equal(t, want, strings.TrimSpace(string(out)), "%s with %q", file, value)
			}
		}
	}
}

// TestTemplatesUseCurrentInputs checks that the workflows `bark actions`
// writes set only inputs their action has and hasn't deprecated, and that
// they set max-prompt-tokens.
func TestTemplatesUseCurrentInputs(t *testing.T) {
	for name, template := range map[string]string{
		"review":         templates.GetDefaultReviewActionTemplate(),
		"pr-description": templates.GetDefaultPRDescriptionActionTemplate(),
		"combined":       templates.GetDefaultCombinedActionTemplate(),
	} {
		var wf workflow
		require.NoError(t, yaml.Unmarshal([]byte(template), &wf))

		actions := 0
		for _, job := range wf.Jobs {
			for _, s := range job.Steps {
				path, _, _ := strings.Cut(s.Uses, "@")
				dir, ours := strings.CutPrefix(path, "ionut-t/bark/")
				if !ours {
					continue
				}
				actions++

				data, err := os.ReadFile(filepath.Join(dir, "action.yaml"))
				require.NoError(t, err)
				var action struct {
					Inputs map[string]struct {
						Deprecated string `yaml:"deprecationMessage"`
					} `yaml:"inputs"`
				}
				require.NoError(t, yaml.Unmarshal(data, &action))

				assert.Contains(t, s.With, "max-prompt-tokens", "%s: %s", name, dir)
				for input := range s.With {
					require.Contains(t, action.Inputs, input, "%s: %s", name, dir)
					assert.Empty(t, action.Inputs[input].Deprecated, "%s: %s: %s", name, dir, input)
				}
			}
		}
		assert.Positive(t, actions, name)
	}
}

// TestAPIKeyCheck runs the script that starts each action. GitHub passes no
// secrets to pull requests from forks or Dependabot, so the api-key input
// is empty there: the action then skips with a notice instead of failing.
// An empty key anywhere else is a missing secret, and fails saying so.
func TestAPIKeyCheck(t *testing.T) {
	tests := []struct {
		name     string
		key      string
		headRepo string
		actor    string
		wantSkip bool
		wantErr  string
	}{
		{name: "key set", key: "k", headRepo: "o/r", actor: "someone"},
		{name: "key set on a fork", key: "k", headRepo: "fork/r", actor: "someone"},
		{name: "fork without key", headRepo: "fork/r", actor: "someone", wantSkip: true},
		{name: "dependabot without key", headRepo: "o/r", actor: "dependabot[bot]", wantSkip: true},
		{name: "missing secret", headRepo: "o/r", actor: "someone", wantErr: "the api-key input is empty"},
		{name: "blank secret", key: " \n", headRepo: "o/r", actor: "someone", wantErr: "the api-key input is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "output")
			require.NoError(t, os.WriteFile(output, nil, 0o644))
			cmd := exec.Command("bash", ".github/actions/api-key-check.sh")
			cmd.Env = append(os.Environ(),
				"BARK_API_KEY="+tt.key,
				"REPO=o/r",
				"PR_HEAD_REPO="+tt.headRepo,
				"ACTOR="+tt.actor,
				"GITHUB_OUTPUT="+output,
			)
			var stdout, stderr strings.Builder
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			out, readErr := os.ReadFile(output)
			require.NoError(t, readErr)

			if tt.wantErr != "" {
				assert.Error(t, err)
				assert.Contains(t, stderr.String(), tt.wantErr)
				assert.NotContains(t, string(out), "skip=true")
				return
			}
			require.NoError(t, err, stderr.String())
			if tt.wantSkip {
				assert.Contains(t, string(out), "skip=true\n")
				assert.Contains(t, stdout.String(), "::notice")
			} else {
				assert.NotContains(t, string(out), "skip=true")
			}
		})
	}
}

// TestActionsSkipWithoutAPIKey checks that each action starts with the
// API key check and that every later step is skipped when it says so:
// checking out, installing Bark and posting are pointless without a key.
func TestActionsSkipWithoutAPIKey(t *testing.T) {
	for file, steps := range scriptSteps(t) {
		if !strings.HasPrefix(file, ".github/actions/") {
			continue
		}
		require.NotEmpty(t, steps, file)
		first := steps[0]
		assert.Equal(t, "key", first.ID, "%s: the first step checks the API key", file)
		assert.Contains(t, first.Run, "api-key-check.sh", file)
		for _, s := range steps[1:] {
			assert.Contains(t, s.If, "steps.key.outputs.skip != 'true'", "%s: step %q runs without an API key", file, s.Name)
		}
	}
}

// TestBarkWorkflowSkipsForks checks that Bark's own workflow doesn't run
// its jobs that need the API key on pull requests from forks or Dependabot,
// which get no secrets.
func TestBarkWorkflowSkipsForks(t *testing.T) {
	data, err := os.ReadFile(".github/workflows/bark.yaml")
	require.NoError(t, err)
	var wf struct {
		Jobs map[string]struct {
			If    string `yaml:"if"`
			Steps []step `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(data, &wf))
	checked := 0
	for name, job := range wf.Jobs {
		needsKey := false
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "$BARK_API_KEY") {
				needsKey = true
			}
		}
		if !needsKey {
			continue
		}
		checked++
		assert.Contains(t, job.If, "github.event.pull_request.head.repo.full_name == github.repository", "job %s", name)
		assert.Contains(t, job.If, "github.actor != 'dependabot[bot]'", "job %s", name)
	}
	assert.Equal(t, 2, checked)
}

// TestDownloadLibraryModules runs download-library-modules.sh with fake bark
// and go commands: it downloads only what Bark lists as module@version,
// asks again for modules reached through a type alias until nothing new
// comes back, runs go outside the checkout without GH_TOKEN, and never
// fails the job.
func TestDownloadLibraryModules(t *testing.T) {
	script, err := filepath.Abs(".github/actions/download-library-modules.sh")
	require.NoError(t, err)

	logGo := "echo \"$* | token=${GH_TOKEN:-} | toolchain=${GOTOOLCHAIN:-} | pwd=$PWD\" >> \"$GO_LOG\"\n"
	// run runs the script with a fake bark answering with bark's script,
	// and a fake go running goScript ("": no go command).
	run := func(t *testing.T, bark, goScript string) (calls []string, barkArgs string) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		require.NoError(t, os.MkdirAll(bin, 0o755))
		log := filepath.Join(dir, "go.log")
		// The fake bark answers pass n with the lines of the n-th
		// answer, and the last answer after that.
		require.NoError(t, os.WriteFile(filepath.Join(bin, "bark"), []byte("#!/bin/bash\n"+
			"echo \"$*\" > \""+dir+"/bark.args\"\n"+
			"n=$(cat \""+dir+"/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \""+dir+"/n\"\n"+bark), 0o755))
		if goScript != "" {
			require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/bash\n"+goScript), 0o755))
		}

		cmd := exec.Command("bash", script)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "GH_TOKEN=secret", "PR_NUMBER=7", "RUNNER_TEMP=" + dir, "GO_LOG=" + log}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))

		data, _ := os.ReadFile(log)
		for l := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			if l != "" {
				calls = append(calls, l)
			}
		}
		args, _ := os.ReadFile(filepath.Join(dir, "bark.args"))
		return calls, strings.TrimSpace(string(args))
	}

	t.Run("modules through an alias, asked for again", func(t *testing.T) {
		bark := "case $n in\n" +
			"1) printf 'k8s.io/klog/v2@v2.120.1\\nNothing to review\\n../escape@v1.0.0\\nexample.com/a..b@v1.0.0\\nx@latest\\n' ;;\n" +
			"*) printf 'github.com/go-logr/logr@v1.4.1\\nk8s.io/klog/v2@v2.120.1\\n' ;;\nesac\n"

		calls, barkArgs := run(t, bark, logGo)

		require.Len(t, calls, 2, "the third pass lists nothing new")
		assert.True(t, strings.HasPrefix(calls[0], "mod download k8s.io/klog/v2@v2.120.1 | token= | toolchain=local | pwd="), calls[0])
		assert.True(t, strings.HasPrefix(calls[1], "mod download github.com/go-logr/logr@v1.4.1 | token= | "), calls[1])
		assert.Contains(t, calls[0], "/bark-modules.", "go runs in a directory of its own, outside the checkout")
		assert.Equal(t, "review --pr 7 --full --library-modules --with-context=true", barkArgs)
	})

	t.Run("bark fails", func(t *testing.T) {
		calls, _ := run(t, "exit 1\n", logGo)

		assert.Empty(t, calls)
	})

	// The script exits 0 in both (run requires it).
	t.Run("go fails", func(t *testing.T) {
		calls, _ := run(t, "printf 'k8s.io/klog/v2@v2.120.1\\n'\n", logGo+"exit 1\n")

		assert.Len(t, calls, 1, "a module that fails isn't retried")
	})

	t.Run("no go command", func(t *testing.T) {
		for _, d := range []string{"/usr/bin", "/bin"} {
			if _, err := os.Stat(filepath.Join(d, "go")); err == nil {
				t.Skip("go is installed in " + d)
			}
		}

		calls, _ := run(t, "printf 'k8s.io/klog/v2@v2.120.1\\n'\n", "")

		assert.Empty(t, calls)
	})
}

// TestLibraryPackagesNotForForks checks that the review action installs
// npm and Python packages only for a pull request from the repository
// itself: under pull_request_target a fork's has the key, and its lockfile
// could name any public package, hashes and all.
func TestLibraryPackagesNotForForks(t *testing.T) {
	data, err := os.ReadFile(".github/actions/bark-review/action.yaml")
	require.NoError(t, err)
	var action compositeAction
	require.NoError(t, yaml.Unmarshal(data, &action))

	found := false
	for _, s := range action.Runs.Steps {
		if strings.Contains(s.Run, "install-library-packages.sh") {
			found = true
			assert.Contains(t, s.If, "github.event.pull_request.head.repo.full_name == github.repository")
			assert.Contains(t, s.If, "inputs.library-code == 'true'")
		}
	}
	assert.True(t, found)
}

// TestInstallLibraryPackages runs install-library-packages.sh with fake
// bark, npm, node (and yarn) and python3 commands: it fetches only what
// Bark lists as "npm name@version hash…" or "pypi name==version hash…",
// keeps an npm tarball, or yarn's zip, only when it matches one of those,
// has pip require the hashes, leaves out packages without a hash unless
// told to, asks again for packages reached through installed ones, runs
// npm and pip outside the checkout with no token, unpacks into
// node_modules without links, installs into a .venv of its own (one by
// one when a wheel is missing), leaves a .venv or node_modules link
// already there alone, and never fails the job.
func TestInstallLibraryPackages(t *testing.T) {
	t.Parallel()

	script, err := filepath.Abs(".github/actions/install-library-packages.sh")
	require.NoError(t, err)
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("the fake node hashes with openssl")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("the fake node reads package.json with node")
	}

	// The fake npm copies TARBALLS/<name with / as _>.tgz, and logs; for
	// locked, leaves a read-only directory with a file in it, logs
	// "locked: read-only" once it is, and fails.
	fakeNpm := "#!/bin/bash\n" +
		"echo \"$* | token=${GH_TOKEN:-} | pwd=$PWD\" >> LOGFILE\n" +
		"spec=$2; dest=''; while [ $# -gt 0 ]; do [ \"$1\" = --pack-destination ] && dest=$2; shift; done\n" +
		"if [ \"${spec%@*}\" = locked ]; then mkdir \"$dest/ro\" && touch \"$dest/ro/f\" && chmod 555 \"$dest/ro\" && [ ! -w \"$dest/ro\" ] && echo 'locked: read-only' >> LOGFILE; exit 1; fi\n" +
		"n=${spec%@*}; f=\"TARBALLS/${n//\\//_}@${spec##*@}.tgz\"; [ -f \"$f\" ] || f=\"TARBALLS/${n//\\//_}.tgz\"; cp \"$f\" \"$dest/p.tgz\"\n"
	// The fake node runs node -e script manifest file on node (realNode),
	// digests (node -e script encoding files…), or, run as
	// yarn (node yarn.js install), copies TARBALLS/zips into ./cache and
	// appends "release=<yarn.js's text>" and the lockfile it was given to
	// TARBALLS/given.all; with an empty yarn.lock, writes its own lockfile
	// version, 8.
	fakeNode := "#!/bin/bash\n" +
		"[ \"$1\" = -e ] && [ \"$3\" = manifest ] && exec REALNODE \"$@\"\n" +
		"if [ \"$1\" != -e ] && [ ! -s yarn.lock ]; then echo \"yarn probe $* | token=${GH_TOKEN:-} | pwd=$PWD\" >> LOGFILE; printf '__metadata:\\n  version: 8\\n' > yarn.lock; exit 0; fi\n" +
		"if [ \"$1\" != -e ]; then echo \"yarn $* | token=${GH_TOKEN:-} | pwd=$PWD\" >> LOGFILE; cp yarn.lock TARBALLS/given.lock; { echo \"release=$(cat \"$1\")\"; cat yarn.lock; } >> TARBALLS/given.all; mkdir -p cache; cp TARBALLS/zips/*.zip cache/; exit 0; fi\n" +
		// node -e script size name version: the size in TARBALLS/sizes; with
		// TARBALLS/stall.js, the script on node (realNode), that preloaded.
		"[ \"$3\" = size ] && [ -f TARBALLS/stall.js ] && exec REALNODE --require TARBALLS/stall.js \"$@\"\n" +
		"if [ \"$3\" = size ]; then awk -v p=\"$4@$5\" '$1 == p { printf \"%s\", $2 }' TARBALLS/sizes 2>/dev/null; exit 0; fi\n" +
		"enc=$3; shift 3; for f in \"$@\"; do if [ \"$enc\" = hex ]; then d=$(openssl dgst -sha512 -r \"$f\" | cut -d' ' -f1); " +
		"else d=$(openssl dgst -sha512 -binary \"$f\" | base64 | tr -d '\\n'); fi; echo \"$d $f\"; done\n"
	// fakeSize, pip's environment's python as python -I -c script size name
	// version hash…, logs the query in TARBALLS/size.log and prints the size
	// in TARBALLS/sizes; with a TARBALLS/pypi directory, it runs the script
	// on python3 (realPython), PyPI's JSON for name's version read from
	// TARBALLS/pypi/<name>.json and its Simple index's (asked for as pip
	// asks) from <name>.simple.json, each URL logged in TARBALLS/urls.log,
	// and pip's tags with
	// a made-up one, bark3, first: one packaging's sys_tags doesn't have.
	// With TARBALLS/oldpip, TargetPython has get_tags, as before pip 23.3.
	fakeSize := "if [ \"$2\" = -c ] && [ \"$4\" = size ]; then echo \"$5==$6 ${*:7}\" >> TARBALLS/size.log\n" +
		"  [ -d TARBALLS/pypi ] && exec REALPYTHON -I TARBALLS/../pypi.py \"${@:3}\"\n" +
		"  awk -v p=\"$5==$6\" '$1 == p { print $2 }' TARBALLS/sizes 2>/dev/null; exit 0; fi\n"
	fakePyPI := "import os, sys, urllib.request\n" +
		"from pip._internal.models.target_python import TargetPython\n" +
		"from pip._vendor.packaging.tags import Tag\n" +
		"method = 'get_sorted_tags' if hasattr(TargetPython, 'get_sorted_tags') else 'get_tags'\n" +
		"pip_tags = getattr(TargetPython, method)\n" +
		"tags = lambda self: [Tag('bark3', 'none', 'any')] + list(pip_tags(self))\n" +
		"if os.path.exists('TARBALLS/oldpip'):\n" +
		"    if method == 'get_sorted_tags': delattr(TargetPython, method)\n" +
		"    method = 'get_tags'\n" +
		"setattr(TargetPython, method, tags)\n" +
		"def urlopen(req, timeout=None):\n" +
		"    url = getattr(req, 'full_url', req)\n" +
		"    open('TARBALLS/urls.log', 'a').write(url + '\\n')\n" +
		"    if url.startswith('https://pypi.org/simple/'):\n" +
		"        assert req.get_header('Accept').startswith('application/vnd.pypi.simple.v1+json'), req.headers\n" +
		"        return open('TARBALLS/pypi/' + url.split('/')[4] + '.simple.json', 'rb')\n" +
		"    assert url.startswith('https://pypi.org/pypi/') and url.endswith('/json'), url\n" +
		"    return open('TARBALLS/pypi/' + url.split('/')[4] + '.json', 'rb')\n" +
		"urllib.request.urlopen = urlopen\n" +
		"prog, sys.argv = sys.argv[1], ['-c'] + sys.argv[2:]\n" +
		"exec(compile(prog, '<size>', 'exec'), {'__name__': '__main__'})\n"
	realPython, _ := exec.LookPath("python3")
	realNode, _ := exec.LookPath("node")
	// The fake python3 makes a venv with fakeVenvPython as its python;
	// with TARBALLS/nopip, fails to make pip's (…/pip).
	fakePython := "#!/bin/bash\n" +
		// python3 -I -c script unpacked limit wheel: the bytes in
		// TARBALLS/unpacked for the wheel's name, else 1.
		"if [ \"$4\" = unpacked ]; then n=$(awk -v w=\"$(basename \"$6\")\" '$1 == w { print $2 }' TARBALLS/unpacked 2>/dev/null); echo \"${n:-1}\"; exit 0; fi\n" +
		"venv=${@: -1}; [ -f TARBALLS/nopip ] && [ \"${venv##*/}\" = pip ] && exit 1\n" +
		"[ \"$2\" = -c ] && { echo \"python3 -c $4\" >> TARBALLS/size.log; exit 0; }\n" +
		"venv=${@: -1}; mkdir -p \"$venv/bin\"; cp TARBALLS/../venvpython \"$venv/bin/python\"; chmod +x \"$venv/bin/python\"\n"
	// fakeVenvPython, as pip (python -I -m pip download|install … -r
	// file), logs the requirements and arguments. Download writes a wheel
	// per requirement to --dest (TARBALLS/wheels' by its name, else an
	// empty one), but none for nowheel; install fails when one has no
	// wheel in --find-links, else lists them in .bark-installed under
	// --prefix.
	fakeVenvPython := "#!/bin/bash\n" + fakeSize +
		"reqs=${@: -1}; dest=''; links=''; a=(\"$@\"); for i in \"${!a[@]}\"; do\n" +
		"  [ \"${a[$i]}\" = --dest ] && dest=${a[$((i+1))]}; [ \"${a[$i]}\" = --find-links ] && links=${a[$((i+1))]}; [ \"${a[$i]}\" = --prefix ] && prefix=${a[$((i+1))]}; done\n" +
		"echo \"pip $4 $(tr '\\n' ' ' < \"$reqs\")| flags=$* | python=$0 | token=${GH_TOKEN:-} | config=${PIP_CONFIG_FILE-unset} | pwd=$PWD\" >> LOGFILE\n" +
		"for r in $(grep -o '^[a-z0-9-]*==[^ ]*' \"$reqs\"); do n=${r%%==*}; v=${r#*==}\n" +
		"  if [ \"$4\" = download ]; then [ \"$n\" = nowheel ] && exit 1; w=$n-$v-py3-none-any.whl\n" +
		"    if [ -f \"TARBALLS/wheels/$w\" ]; then cp \"TARBALLS/wheels/$w\" \"$dest/\"; else touch \"$dest/$w\"; fi\n" +
		"  elif [ ! -f \"$links/$n-$v-py3-none-any.whl\" ]; then exit 1; fi\n" +
		"done\n" +
		"[ \"$4\" = install ] && grep -o '^[a-z0-9-]*==[^ ]*' \"$reqs\" >> \"$prefix/.bark-installed\"; exit 0\n"

	// packTarball packs a package.json naming name, and a link, with what
	// extra adds to the package directory, and returns the tarball's
	// integrity; tarball, without extra.
	packTarball := func(t *testing.T, dir, name string, extra func(pkg string)) string {
		t.Helper()
		src := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(src, "package"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "package/package.json"), []byte(`{"name": "`+name+`"}`), 0o644))
		require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(src, "package/link")))
		if extra != nil {
			extra(filepath.Join(src, "package"))
		}
		tgz := filepath.Join(dir, strings.ReplaceAll(name, "/", "_")+".tgz")
		out, err := exec.Command("tar", "-czf", tgz, "-C", src, "package").CombinedOutput()
		require.NoError(t, err, string(out))
		data, err := os.ReadFile(tgz)
		require.NoError(t, err)
		sum := sha512.Sum512(data)
		return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	}
	tarball := func(t *testing.T, dir, name string) string { return packTarball(t, dir, name, nil) }

	// packYarnZip writes a zip as yarn's cache has, node_modules/<name>/,
	// with pad zero bytes in a file of its own, to TARBALLS/zips, and
	// returns its checksum; yarnZip, with none.
	packYarnZip := func(t *testing.T, dir, name string, pad int) string {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "zips"), 0o755))
		f, err := os.Create(filepath.Join(dir, "zips", strings.ReplaceAll(name, "/", "-")+".zip"))
		require.NoError(t, err)
		zw := zip.NewWriter(f)
		w, err := zw.Create("node_modules/" + name + "/package.json")
		require.NoError(t, err)
		_, err = w.Write([]byte(`{"name": "` + name + `"}`))
		require.NoError(t, err)
		if pad > 0 {
			w, err = zw.Create("node_modules/" + name + "/pad")
			require.NoError(t, err)
			_, err = w.Write(make([]byte, pad))
			require.NoError(t, err)
		}
		require.NoError(t, zw.Close())
		require.NoError(t, f.Close())
		data, err := os.ReadFile(f.Name())
		require.NoError(t, err)
		sum := sha512.Sum512(data)
		return hex.EncodeToString(sum[:])
	}
	yarnZip := func(t *testing.T, dir, name string) string { return packYarnZip(t, dir, name, 0) }
	// yarnDist is the yarn release npm pack fetches.
	yarnDist := func(t *testing.T, dir string) {
		t.Helper()
		src := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(src, "package/bin"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "package/bin/yarn.js"), nil, 0o644))
		out, err := exec.Command("tar", "-czf", filepath.Join(dir, "@yarnpkg_cli-dist.tgz"), "-C", src, "package").CombinedOutput()
		require.NoError(t, err, string(out))
	}

	// yarnRelease is yarn release version, its yarn.js saying the version.
	yarnRelease := func(t *testing.T, dir, version string) {
		t.Helper()
		src := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(src, "package/bin"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "package/bin/yarn.js"), []byte(version), 0o644))
		out, err := exec.Command("tar", "-czf", filepath.Join(dir, "@yarnpkg_cli-dist@"+version+".tgz"), "-C", src, "package").CombinedOutput()
		require.NoError(t, err, string(out))
	}

	type result struct {
		calls      []string
		checkout   string
		barkPasses int
		out        string
	}
	run := func(t *testing.T, tarballs, bark string, env []string, setup func(checkout string)) result {
		t.Helper()
		dir := t.TempDir()
		bin, checkout := filepath.Join(dir, "bin"), filepath.Join(dir, "checkout")
		require.NoError(t, os.MkdirAll(bin, 0o755))
		require.NoError(t, os.MkdirAll(checkout, 0o755))
		if setup != nil {
			setup(checkout)
		}
		log := filepath.Join(dir, "calls.log")
		require.NoError(t, os.WriteFile(filepath.Join(bin, "bark"), []byte("#!/bin/bash\n"+
			"n=$(cat \""+dir+"/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \""+dir+"/n\"\n"+bark), 0o755))
		// The script runs npm, node and pip with no environment: paths are
		// written into the fakes.
		fill := func(s string) []byte {
			return []byte(strings.NewReplacer("LOGFILE", log, "TARBALLS", tarballs, "REALPYTHON", realPython, "REALNODE", realNode).Replace(s))
		}
		require.NoError(t, os.WriteFile(filepath.Join(bin, "npm"), fill(fakeNpm), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "node"), fill(fakeNode), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "python3"), fill(fakePython), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "../venvpython"), fill(fakeVenvPython), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "../pypi.py"), fill(fakePyPI), 0o644))

		cmd := exec.Command("bash", script)
		cmd.Dir = checkout
		cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "GH_TOKEN=secret", "PR_NUMBER=7", "RUNNER_TEMP=" + dir}, env...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		left, err := filepath.Glob(filepath.Join(dir, "bark-packages.*"))
		require.NoError(t, err)
		assert.Empty(t, left, "the work directory is removed on exit")

		var res result
		data, _ := os.ReadFile(log)
		for l := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			if l != "" {
				res.calls = append(res.calls, l)
			}
		}
		n, _ := os.ReadFile(filepath.Join(dir, "n"))
		res.barkPasses, _ = strconv.Atoi(strings.TrimSpace(string(n)))
		res.checkout = checkout
		res.out = string(out)
		return res
	}

	// pipInstalled lists the requirements pip installed into the checkout's
	// .venv, sorted.
	pipInstalled := func(t *testing.T, res result) []string {
		t.Helper()
		data, _ := os.ReadFile(filepath.Join(res.checkout, ".venv/.bark-installed"))
		got := strings.Fields(string(data))
		slices.Sort(got)
		return got
	}

	t.Run("packages, then those reached through them", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		zod, runner := tarball(t, tarballs, "zod"), tarball(t, tarballs, "@vitest/runner")
		tarball(t, tarballs, "evil")
		h1, h2 := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("2", 64)
		other := "sha512-" + strings.Repeat("Q", 86) + "=="
		bark := "case $n in\n" +
			"1) printf '%s\\n' 'k8s.io/klog/v2@v2.120.1' 'npm zod@3.22.4 " + other + " " + zod + "' 'npm evil@1.0.0 " + other + "' 'npm unhashed@1.0.0'" +
			" 'npm ../x@1.0.0 " + zod + "' 'pypi requests==2.31.0 " + h1 + " " + h2 + "' 'pypi nowheel==1.0 " + h1 + "' 'pypi unhashed==1.0' 'pypi a;b==1 " + h1 + "' ;;\n" +
			"*) printf '%s\\n' 'npm zod@3.22.4 " + zod + "' 'npm @vitest/runner@2.1.1 " + runner + "' ;;\nesac\n"

		res := run(t, tarballs, bark, nil, nil)

		assert.Equal(t, 3, res.barkPasses, "the third pass lists nothing new")
		var npm, pip []string
		for _, c := range res.calls {
			assert.Contains(t, c, "| token= |", "no token: %s", c)
			assert.NotContains(t, c, "pwd="+res.checkout, "outside the checkout: %s", c)
			if strings.HasPrefix(c, "pack ") {
				spec := strings.Fields(c)[1]
				npm = append(npm, spec)
				if strings.HasPrefix(spec, "@") {
					assert.Contains(t, c, " --@vitest:registry=https://registry.npmjs.org/ ", "npm's builtin npmrc can't send a scope elsewhere")
				} else {
					assert.NotContains(t, c, ":registry=", c)
				}
			} else {
				pip = append(pip, c)
			}
		}
		assert.Equal(t, []string{"evil@1.0.0", "zod@3.22.4", "@vitest/runner@2.1.1"}, npm)
		require.Len(t, pip, 4, "downloads all at once, then one by one; installs what came")
		assert.True(t, strings.HasPrefix(pip[0], "pip download nowheel==1.0 --hash="+h1+" requests==2.31.0 --hash="+h1+" --hash="+h2+" |"), pip[0])
		assert.True(t, strings.HasPrefix(pip[1], "pip download nowheel==1.0 --hash="+h1+" |"), pip[1])
		assert.True(t, strings.HasPrefix(pip[2], "pip download requests==2.31.0 --hash="+h1+" --hash="+h2+" |"), pip[2])
		assert.True(t, strings.HasPrefix(pip[3], "pip install requests==2.31.0 --hash="+h1+" --hash="+h2+" |"), pip[3])
		for _, c := range pip {
			assert.Contains(t, c, "--no-deps --only-binary=:all:")
			assert.Contains(t, c, "--require-hashes")
			assert.Regexp(t, `python=\S*/bark-packages\.[^/ ]+/pip/bin/python `, c, ".venv's python never starts")
			assert.Contains(t, c, "| config=/dev/null |", "no pip config file, not even the system's (--isolated reads it)")
		}
		assert.Regexp(t, `--no-index --find-links \S*/wheels\.\S+ .*--prefix \S*/checkout/\.venv `, pip[3], "into .venv, from the wheels downloaded")

		for _, p := range []string{"zod", "@vitest/runner"} {
			assert.FileExists(t, filepath.Join(res.checkout, "node_modules", p, "package.json"))
			_, err := os.Lstat(filepath.Join(res.checkout, "node_modules", p, "link"))
			assert.True(t, os.IsNotExist(err), "links are removed")
		}
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/evil"), "not the lockfile's tarball")
		assert.FileExists(t, filepath.Join(res.checkout, ".venv/bin/python"))
	})

	t.Run("yarn's checksums", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		yarnDist(t, tarballs)
		zod, runner := yarnZip(t, tarballs, "zod"), yarnZip(t, tarballs, "@vitest/runner")
		yarnZip(t, tarballs, "evil")
		bark := "printf '%s\\n' 'npm zod@3.22.2 yarn:" + zod + "' 'npm @vitest/runner@2.1.1 yarn:10c0/" + runner + "' 'npm evil@1.0.0 yarn:" + strings.Repeat("0", 128) + "'\n"

		res := run(t, tarballs, bark, nil, func(checkout string) {
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "package.json"), []byte(`{"packageManager": "yarn@3.4.1+sha224.abc"}`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "yarn.lock"), []byte("# yarn\n\n__metadata:\n  version: 4\n  cacheKey: 8\n\n\"a@npm:^1.0.0\":\n  version: 1.0.0\n"), 0o644))
		})

		// Yarn's lockfile holds the packages alone, with their checksums
		// and no dependencies: it fetches nothing else. Its version is
		// yarn's own, not the checkout's older one, which yarn would
		// migrate by resolving again; the cacheKey is the checkout's.
		given, err := os.ReadFile(filepath.Join(tarballs, "given.lock"))
		require.NoError(t, err)
		assert.Equal(t, "__metadata:\n  version: 8\n  cacheKey: 8\n"+
			"\n\"@vitest/runner@npm:2.1.1\":\n  version: 2.1.1\n  resolution: \"@vitest/runner@npm:2.1.1\"\n  checksum: 10c0/"+runner+"\n  languageName: node\n  linkType: hard\n"+
			"\n\"evil@npm:1.0.0\":\n  version: 1.0.0\n  resolution: \"evil@npm:1.0.0\"\n  checksum: "+strings.Repeat("0", 128)+"\n  languageName: node\n  linkType: hard\n"+
			"\n\"zod@npm:3.22.2\":\n  version: 3.22.2\n  resolution: \"zod@npm:3.22.2\"\n  checksum: "+zod+"\n  languageName: node\n  linkType: hard\n",
			string(given))

		var calls []string
		for _, c := range res.calls {
			assert.Contains(t, c, "| token= |", "no token: %s", c)
			assert.NotContains(t, c, "pwd="+res.checkout, "outside the checkout: %s", c)
			calls = append(calls, c[:strings.Index(c, " |")])
		}
		require.Len(t, calls, 3)
		assert.True(t, strings.HasPrefix(calls[0], "pack @yarnpkg/cli-dist@3.4.1 "), calls[0])
		assert.Contains(t, calls[0], " --@yarnpkg:registry=https://registry.npmjs.org/ ", "yarn's release, which runs, from the public registry")
		assert.True(t, strings.HasPrefix(calls[1], "yarn probe "), calls[1])
		assert.True(t, strings.HasSuffix(calls[2], "/bin/yarn.js install --mode=skip-build"), calls[2])
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/zod/package.json"))
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/@vitest/runner/package.json"))
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/evil"), "no zip matches its checksum")
	})

	t.Run("yarn: a package already in node_modules is left alone, not reported", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		yarnDist(t, tarballs)
		zod := yarnZip(t, tarballs, "zod")
		bark := "printf '%s\\n' 'npm zod@3.22.2 yarn:" + zod + "' 'npm there@1.0.0 yarn:" + strings.Repeat("0", 128) + "'\n"

		res := run(t, tarballs, bark, nil, func(checkout string) {
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "package.json"), []byte(`{"packageManager": "yarn@3.4.1"}`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "yarn.lock"), []byte("__metadata:\n  version: 6\n  cacheKey: 8\n"), 0o644))
			require.NoError(t, os.MkdirAll(filepath.Join(checkout, "node_modules/there"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "node_modules/there/index.js"), []byte("mine"), 0o644))
		})

		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/zod/package.json"))
		mine, err := os.ReadFile(filepath.Join(res.checkout, "node_modules/there/index.js"))
		require.NoError(t, err, "the package already there is kept")
		assert.Equal(t, "mine", string(mine))
		assert.NoFileExists(t, filepath.Join(res.checkout, "node_modules/there/package.json"))
		assert.NotContains(t, res.out, "there@1.0.0: no zip matching", "skipped, so not said to have no matching zip")
	})

	t.Run("yarn's release, fetched once for every pass", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		yarnDist(t, tarballs)
		zod, runner := yarnZip(t, tarballs, "zod"), yarnZip(t, tarballs, "@vitest/runner")
		bark := "case $n in\n" +
			"1) printf '%s\\n' 'npm zod@3.22.2 yarn:" + zod + "' ;;\n" +
			"*) printf '%s\\n' 'npm zod@3.22.2 yarn:" + zod + "' 'npm @vitest/runner@2.1.1 yarn:" + runner + "' ;;\nesac\n"

		res := run(t, tarballs, bark, nil, func(checkout string) {
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "package.json"), []byte(`{"packageManager": "yarn@3.4.1"}`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "yarn.lock"), []byte("__metadata:\n  version: 6\n  cacheKey: 8\n"), 0o644))
		})

		packs := 0
		for _, c := range res.calls {
			if strings.HasPrefix(c, "pack @yarnpkg/cli-dist@3.4.1 ") {
				packs++
			}
		}
		assert.Equal(t, 1, packs)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/zod/package.json"))
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/@vitest/runner/package.json"))
	})

	t.Run("yarn projects in subfolders, each with its own release and cacheKey", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		yarnRelease(t, tarballs, "3.4.1")
		yarnRelease(t, tarballs, "4.1.0")
		yarnRelease(t, tarballs, "4.2.0")
		yarnRelease(t, tarballs, "4.0.0-rc.42")
		axios, ms, debug := yarnZip(t, tarballs, "axios"), yarnZip(t, tarballs, "ms"), yarnZip(t, tarballs, "debug")
		semver, uuid := yarnZip(t, tarballs, "semver"), yarnZip(t, tarballs, "uuid")
		// Lockfiles not in the layout yarn writes: what's under __metadata
		// isn't read, so there is no cacheKey, rather than one YAML may not
		// give.
		odd := []string{
			"\"__metadata\":\n  version: 6\n  \"cacheKey\": '11'\n",                                     // quoted keys and value
			"__metadata:\n    version: 6\n    cacheKey: 11\n",                                           // another indentation
			"__metadata: # cache settings\n  version: 8\n  cacheKey: 12\n",                              // a comment
			"__metadata:\n  version: 8\n  # the format\n  cacheKey: 12\n",                               // a comment line
			"__metadata:\n  version: 8\n  cacheKey: 12 # checksum format\n",                             // a comment after the value
			"__metadata:\n  version: 8\n  custom:\n    cacheKey: bad\n  cacheKey: 12\n",                 // a mapping in it
			"__metadata:\n  version: 8\n  cacheKey: '12''extra'\n",                                      // an escaped quote
			"__metadata: 'not''a map\n  cacheKey: 12\n  end'\n",                                         // a scalar
			"__metadata:\n  'not a map\n  cacheKey: 12\n  end'\n",                                       // a scalar from the next line
			"__metadata:\n  version: \"8\n  cacheKey: 12\n  end\"\n",                                    // a scalar over the cacheKey line
			"__metadata:\n  note: '''starts with a quote\n  cacheKey: 12\n  ends here'\n",               // an escape opening a scalar
			"__metadata:\n  version: 8\n  extra: {\n  cacheKey: 12\n  }\n",                              // a flow mapping
			"__metadata:\n  version: 8\n  note: 'it''s fine'\n  cacheKey: 12\n",                         // another key
			"__metadata:\n  version: 8\n  cacheKey: 12\n  cacheKey: 13\n",                               // twice
			"# yarn\n\"a@npm:1.0.0\":\n  version: 1.0.0\n\n__metadata:\n  version: 8\n  cacheKey: 12\n", // not first
			"__metadata:\n  version: 8\n  cacheKey: 12\n\n  custom: true\n",                             // more after a blank line
			"__metadata:\n  version: 8\n  cacheKey: 12\n\n\n  cacheKey: 13\n",                           // twice, a blank line between
		}
		zod, runner := yarnZip(t, tarballs, "zod"), yarnZip(t, tarballs, "@vitest/runner")
		lodash, chalk := yarnZip(t, tarballs, "lodash"), yarnZip(t, tarballs, "chalk")
		react, vue := yarnZip(t, tarballs, "react"), yarnZip(t, tarballs, "vue")
		bark := "printf '%s\\n' 'npm lodash@4.17.21 yarn:" + lodash + "'" +
			" 'npm zod@3.22.2 dir=apps/web yarn:" + zod + "'" +
			" 'npm @vitest/runner@2.1.1 dir=apps/admin yarn:" + runner + "'" +
			" 'npm chalk@5.3.0 dir=apps/deep/app yarn:" + chalk + "'" +
			" 'npm react@18.2.0 dir=libs/pnpm yarn:" + react + "'" +
			" 'npm vue@3.4.0 dir=libs/nokey yarn:" + vue + "'" +
			" 'npm axios@1.6.0 dir=apps/newline yarn:" + axios + "'" +
			" 'npm ms@2.1.3 dir=apps/nested yarn:" + ms + "'" +
			" 'npm debug@4.3.4 dir=apps/rc yarn:" + debug + "'" +
			" 'npm semver@7.6.0 dir=apps/written yarn:" + semver + "'" +
			" 'npm uuid@9.0.1 dir=apps/crlf yarn:" + uuid + "'"
		for i := range odd {
			bark += fmt.Sprintf(" 'npm vue@3.4.0 dir=libs/odd%d yarn:%s'", i, vue)
		}
		bark += "\n"
		write := func(checkout, name, text string) {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(checkout, name)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(checkout, name), []byte(text), 0o644))
		}

		res := run(t, tarballs, bark, nil, func(checkout string) {
			// The root's project: yarn 3.4.1, cacheKey 8.
			write(checkout, "package.json", `{"packageManager": "yarn@3.4.1"}`)
			write(checkout, "yarn.lock", "__metadata:\n  version: 6\n  cacheKey: 8\n")
			// Its own release and cacheKey.
			write(checkout, "apps/web/package.json", `{"name": "web", "packageManager": "yarn@4.1.0"}`)
			write(checkout, "apps/web/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c0\n")
			// No packageManager: the root's release, as corepack finds it;
			// its own cacheKey.
			write(checkout, "apps/admin/package.json", `{"name": "admin"}`)
			write(checkout, "apps/admin/yarn.lock", "__metadata:\n  version: 6\n  cacheKey: 9\n")
			// The nearest packageManager up the tree, under the root.
			write(checkout, "apps/deep/package.json", `{"packageManager": "yarn@4.2.0"}`)
			write(checkout, "apps/deep/app/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c1\n")
			// Another package manager's packageManager stops the walk.
			write(checkout, "libs/pnpm/package.json", `{"packageManager": "pnpm@9.0.0"}`)
			write(checkout, "libs/pnpm/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c0\n")
			// A yarn.lock without a cacheKey: not the root's, nor one
			// outside its __metadata.
			write(checkout, "libs/nokey/package.json", `{"packageManager": "yarn@4.1.0"}`)
			write(checkout, "libs/nokey/yarn.lock", "# yarn\n\n__metadata:\n  version: 8\n\n\"a@npm:1.0.0\":\n  cacheKey: 10c0\n")
			// The package.json has a newline after the packageManager key.
			write(checkout, "apps/newline/package.json", "{\n  \"packageManager\":\n    \"yarn@4.1.0+sha512.abc\"\n}\n")
			write(checkout, "apps/newline/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c2\n")
			// A packageManager inside another object isn't the project's:
			// the root's.
			write(checkout, "apps/nested/package.json", `{"config": {"packageManager": "yarn@4.2.0"}}`)
			write(checkout, "apps/nested/yarn.lock", "__metadata:\n  version: 6\n  cacheKey: 7\n")
			// The layout yarn writes, its header comments too.
			write(checkout, "apps/written/package.json", `{"packageManager": "yarn@v4.1.0"}`)
			write(checkout, "apps/written/yarn.lock", "# This file is generated by running \"yarn install\" inside your project.\n"+
				"# Manual changes might be lost - proceed with caution!\n\n__metadata:\n  version: 8\n  cacheKey: 10c0\n\n\"a@npm:1.0.0\":\n  version: 1.0.0\n")
			// The same with CRLF line endings, as a checkout can have them.
			write(checkout, "apps/crlf/package.json", `{"packageManager": "yarn@4.1.0"}`)
			write(checkout, "apps/crlf/yarn.lock", "# yarn\r\n\r\n__metadata:\r\n  version: 8\r\n  cacheKey: 10c5\r\n\r\n\"a@npm:1.0.0\":\r\n  version: 1.0.0\r\n")
			for i, lock := range odd {
				write(checkout, fmt.Sprintf("libs/odd%d/package.json", i), `{"packageManager": "yarn@4.1.0"}`)
				write(checkout, fmt.Sprintf("libs/odd%d/yarn.lock", i), lock)
			}
			// A prerelease.
			write(checkout, "apps/rc/package.json", `{"packageManager": "yarn@4.0.0-rc.42"}`)
			write(checkout, "apps/rc/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c3\n")
		})

		for dir, name := range map[string]string{
			".": "lodash", "apps/web": "zod", "apps/admin": "@vitest/runner", "apps/deep/app": "chalk",
			"apps/newline": "axios", "apps/nested": "ms", "apps/rc": "debug", "apps/written": "semver", "apps/crlf": "uuid",
		} {
			assert.FileExists(t, filepath.Join(res.checkout, dir, "node_modules", name, "package.json"))
		}
		assert.NoDirExists(t, filepath.Join(res.checkout, "libs/pnpm/node_modules/react"), "pnpm's project, no yarn release")
		assert.NoDirExists(t, filepath.Join(res.checkout, "libs/nokey/node_modules/vue"), "no cacheKey in its yarn.lock")
		for i, lock := range odd {
			assert.NoDirExists(t, filepath.Join(res.checkout, fmt.Sprintf("libs/odd%d/node_modules/vue", i)), lock)
		}
		assert.Contains(t, res.out, "libs/pnpm")
		assert.Contains(t, res.out, "libs/nokey")

		// Each package fetched by its project's release, with its
		// project's cacheKey.
		given, err := os.ReadFile(filepath.Join(tarballs, "given.all"))
		require.NoError(t, err)
		fetched := map[string]string{}
		release, key := "", ""
		for l := range strings.SplitSeq(string(given), "\n") {
			switch {
			case strings.HasPrefix(l, "release="):
				release = strings.TrimPrefix(l, "release=")
			case strings.HasPrefix(l, "  cacheKey: "):
				key = strings.TrimPrefix(l, "  cacheKey: ")
			case strings.HasPrefix(l, "  resolution: "):
				fetched[strings.Trim(strings.TrimPrefix(l, "  resolution: "), `"`)] = release + " " + key
			}
		}
		assert.Equal(t, map[string]string{
			"lodash@npm:4.17.21":       "3.4.1 8",
			"zod@npm:3.22.2":           "4.1.0 10c0",
			"@vitest/runner@npm:2.1.1": "3.4.1 9",
			"chalk@npm:5.3.0":          "4.2.0 10c1",
			"axios@npm:1.6.0":          "4.1.0 10c2",
			"ms@npm:2.1.3":             "3.4.1 7",
			"debug@npm:4.3.4":          "4.0.0-rc.42 10c3",
			"semver@npm:7.6.0":         "4.1.0 10c0",
			"uuid@npm:9.0.1":           "4.1.0 10c5",
		}, fetched)

		// The repository root with no yarn project of its own.
		only := run(t, tarballs, "printf '%s\\n' 'npm zod@3.22.2 dir=apps/web yarn:"+zod+"'\n", nil, func(checkout string) {
			write(checkout, "apps/web/package.json", `{"packageManager": "yarn@4.1.0"}`)
			write(checkout, "apps/web/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c0\n")
		})
		assert.FileExists(t, filepath.Join(only.checkout, "apps/web/node_modules/zod/package.json"))

		// No packageManager up the tree: corepack takes devEngines'
		// exact version from the topmost package.json, not the nearest.
		devBark := "printf '%s\\n' 'npm zod@3.22.2 dir=apps/web yarn:" + zod + "'\n"
		devSetup := func(root string) func(string) {
			return func(checkout string) {
				write(checkout, "package.json", root)
				write(checkout, "apps/web/package.json", `{"devEngines": {"packageManager": {"name": "yarn", "version": "4.1.0"}}}`)
				write(checkout, "apps/web/yarn.lock", "__metadata:\n  version: 8\n  cacheKey: 10c0\n")
			}
		}
		// npm semver's exact versions: a v prefix, spaces around.
		for _, version := range []string{"4.2.0", "v4.2.0", " 4.2.0 ", "4.2.0+build.1", "4.2.0" + strings.Repeat(" ", 251), // 256
			"yarn@ 4.2.0 ", "yarn@v4.2.0+sha512.abc"} {
			require.NoError(t, os.Remove(filepath.Join(tarballs, "given.all")), version)
			root := `{"devEngines": {"packageManager": {"name": "yarn", "version": "` + version + `"}}}`
			if strings.HasPrefix(version, "yarn@") {
				root = `{"packageManager": "` + version + `"}`
			}
			dev := run(t, tarballs, devBark, nil, devSetup(root))
			assert.FileExists(t, filepath.Join(dev.checkout, "apps/web/node_modules/zod/package.json"), version)
			given, err = os.ReadFile(filepath.Join(tarballs, "given.all"))
			require.NoError(t, err, version)
			assert.True(t, strings.HasPrefix(string(given), "release=4.2.0\n"), "%s: %s", version, given)
		}
		for _, root := range []string{
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "^4.2.0"}}}`, // a range: resolved online
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "4.2.0+bad suffix"}}}`,
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "04.2.0"}}}`,
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "4.2.0-01"}}}`,
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "=4.2.0"}}}`,
			`{"packageManager": "yarn@4.2.0+bad suffix"}`,
			`{"packageManager": "yarn@4.2.\u00000"}`, // a NUL, which the shell would drop
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "4.2.\u00000"}}}`,
			// Past npm semver's limits: a number over 2^53-1, over 256 characters.
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "9007199254740992.0.0"}}}`,
			`{"packageManager": "yarn@4.2.0+` + strings.Repeat("a", 251) + `"}`,
			`{"devEngines": {"packageManager": {"name": "yarn", "version": "4.2.0` + strings.Repeat(" ", 252) + `"}}}`, // 257
			`{"devEngines": {"packageManager": {"name": "pnpm", "version": "9.0.0"}}}`,
			`{"devEngines": {"packageManager": [{"name": "yarn", "version": "4.2.0"}]}}`, // corepack ignores arrays
			`{"name": "root"}`,
		} {
			dev := run(t, tarballs, devBark, nil, devSetup(root))
			assert.NoDirExists(t, filepath.Join(dev.checkout, "apps/web/node_modules/zod"), root)
		}

		packs := map[string]int{}
		for _, c := range res.calls {
			if strings.HasPrefix(c, "pack @yarnpkg/cli-dist@") {
				packs[strings.Fields(c)[1]]++
			}
		}
		assert.Equal(t, map[string]int{"@yarnpkg/cli-dist@3.4.1": 1, "@yarnpkg/cli-dist@4.1.0": 1, "@yarnpkg/cli-dist@4.2.0": 1, "@yarnpkg/cli-dist@4.0.0-rc.42": 1}, packs,
			"each release fetched once, shared by the projects naming it")
	})

	t.Run("without hashes", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		tarball(t, tarballs, "zod")
		bark := "printf '%s\\n' 'npm zod@3.22.4' 'pypi requests==2.31.0'\n"

		res := run(t, tarballs, bark, nil, nil)
		assert.Empty(t, res.calls, "left out unless told")

		res = run(t, tarballs, bark, []string{"BARK_LIBRARY_WITHOUT_HASHES=true"}, nil)
		require.Len(t, res.calls, 3)
		assert.True(t, strings.HasPrefix(res.calls[0], "pack zod@3.22.4 "), res.calls[0])
		assert.True(t, strings.HasPrefix(res.calls[1], "pip download requests==2.31.0 |"), res.calls[1])
		assert.True(t, strings.HasPrefix(res.calls[2], "pip install requests==2.31.0 |"), res.calls[2])
		assert.NotContains(t, res.calls[1]+res.calls[2], "--require-hashes")
		assert.Contains(t, res.calls[1], "| config=/dev/null |")
		assert.Contains(t, res.calls[2], "| config=/dev/null |")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/zod/package.json"))
	})

	t.Run("over library-code-max-size", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		zod, big := tarball(t, tarballs, "zod"), tarball(t, tarballs, "big")
		h := "sha256:" + strings.Repeat("1", 64)
		mb := 1048576
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "sizes"), fmt.Appendf(nil,
			"zod@3.22.4 %d\nbig@1.0.0 %d\ntorch==2.3.0 %d\nrequests==2.31.0 %d\n", mb, 300*mb, 800*mb, mb), 0o644))
		bark := "printf '%s\\n' 'npm zod@3.22.4 " + zod + "' 'npm big@1.0.0 " + big + "' 'pypi torch==2.3.0 " + h + "' 'pypi requests==2.31.0 " + h + "'\n"
		installed := func(res result) (npm, pip []string) {
			for _, c := range res.calls {
				f := strings.Fields(c)
				if f[0] == "pack" {
					npm = append(npm, f[1])
					continue
				}
				if f[1] != "install" {
					continue
				}
				for _, w := range f[2:] {
					if w == "|" {
						break
					}
					if strings.Contains(w, "==") {
						pip = append(pip, w)
					}
				}
			}
			return npm, pip
		}

		npm, pip := installed(run(t, tarballs, bark, nil, nil))
		assert.Equal(t, []string{"zod@3.22.4"}, npm, "big's 300 MB is over the 200 MB default")
		assert.Equal(t, []string{"requests==2.31.0"}, pip)
		queries, err := os.ReadFile(filepath.Join(tarballs, "size.log"))
		require.NoError(t, err)
		assert.Contains(t, string(queries), "torch==2.3.0 "+h, "the wheel's size among those the hashes allow")

		npm, pip = installed(run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=0"}, nil))
		assert.Equal(t, []string{"big@1.0.0", "zod@3.22.4"}, npm, "0: no cap")
		assert.Equal(t, []string{"requests==2.31.0", "torch==2.3.0"}, pip)

		npm, _ = installed(run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=500"}, nil))
		assert.Equal(t, []string{"big@1.0.0", "zod@3.22.4"}, npm)
	})

	t.Run("library-code-max-size with leading zeros, or too large", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		nine := tarball(t, tarballs, "nine")
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "sizes"), fmt.Appendf(nil, "nine@1.0.0 %d\n", 9*1048576), 0o644))
		bark := "printf '%s\\n' 'npm nine@1.0.0 " + nine + "'\n"

		res := run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=08"}, nil)
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/nine"), "08 is 8 MB, not an octal error")
		res = run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=010"}, nil)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/nine/package.json"), "010 is 10 MB, not 8")
		res = run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=000"}, nil)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/nine/package.json"), "000 is 0: no cap")

		// Past what the shell's arithmetic holds: the default, said so.
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "sizes"), fmt.Appendf(nil, "nine@1.0.0 %d\n", 300*1048576), 0o644))
		res = run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=99999999999999999999"}, nil)
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/nine"), "the 200 MB default")
		assert.Contains(t, res.out, "library-code-max-size is 99999999999999999999, not a whole number of MB up to 999999999; using 200")
	})

	t.Run("a stalled registry: npm's size fetches time out", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		meta, tar := tarball(t, tarballs, "slowmeta"), tarball(t, tarballs, "slowtar")
		// fetch answers after 2 s, unless its signal aborts first, with a
		// size over the cap; AbortSignal.timeout's are logged, and fire at
		// once. slowmeta's metadata stalls, slowtar's tarball.
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "stall.js"), []byte(`
const fs = require("fs");
const timeout = AbortSignal.timeout.bind(AbortSignal);
AbortSignal.timeout = ms => { fs.appendFileSync(require("path").join(__dirname, "timeouts.log"), ms + "\n"); return timeout(1); };
const huge = { get: () => "bytes 0-0/999999999999" };
globalThis.fetch = (url, opts = {}) => {
  const tarball = url.endsWith(".tgz");
  const reply = tarball ? { ok: true, headers: huge, body: null } : { ok: true, json: async () => ({ dist: { tarball: url + "/-/x-1.0.0.tgz" } }) };
  const stalls = tarball === url.includes("slowtar");
  if (!stalls) return Promise.resolve(reply);
  return new Promise((resolve, reject) => {
    const late = setTimeout(() => resolve(reply), 2000);
    opts.signal?.addEventListener("abort", () => { clearTimeout(late); reject(opts.signal.reason); });
  });
};
`), 0o644))
		bark := "printf '%s\\n' 'npm slowmeta@1.0.0 " + meta + "' 'npm slowtar@1.0.0 " + tar + "'\n"

		res := run(t, tarballs, bark, nil, nil)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/slowmeta/package.json"), "a size not told in time is unknown")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/slowtar/package.json"), "a size not told in time is unknown")
		timeouts, err := os.ReadFile(filepath.Join(tarballs, "timeouts.log"))
		require.NoError(t, err)
		assert.Equal(t, strings.Repeat("30000\n", 3), string(timeouts), "30 s, as pypi_size's: slowmeta's metadata; slowtar's metadata and tarball")
	})

	t.Run("the size of the wheel pip picks for this Python", func(t *testing.T) {
		t.Parallel()

		if realPython == "" || exec.Command(realPython, "-I", "-c", "import pip._vendor.packaging.tags").Run() != nil {
			t.Skip("needs python3 with pip")
		}
		out, err := exec.Command(realPython, "-I", "-c", "from pip._internal.models.target_python import TargetPython\n"+
			"t = TargetPython()\nfor tag in (t.get_sorted_tags() if hasattr(t, 'get_sorted_tags') else t.get_tags()): print(tag)").Output()
		require.NoError(t, err)
		supported := strings.Fields(string(out))
		require.NotEmpty(t, supported)
		best := supported[0] // e.g. cp313-cp313-manylinux_2_36_x86_64
		platform := strings.SplitN(best, "-", 3)[2]
		require.NotEqual(t, "any", platform, "the interpreter's first tag is a platform's")
		// Another architecture on the same OS, and another Python on this
		// platform: the OS name the old filter looked for is in both.
		otherArch := strings.NewReplacer("x86_64", "aarch64", "aarch64", "x86_64", "arm64", "x86_64").Replace(best)
		if strings.Contains(best, "macosx") && strings.Contains(best, "x86_64") {
			otherArch = strings.ReplaceAll(best, "x86_64", "arm64")
		}
		if otherArch == best { // s390x, ppc64le…
			otherArch = best + "_other"
		}
		otherPython := "cp27-cp27mu-" + platform
		require.NotContains(t, supported, otherArch)
		require.NotContains(t, supported, otherPython)

		tarballs := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(tarballs, "pypi"), 0o755))
		const kb, mb = 1 << 10, 1 << 20
		hash := func(n int) string { return fmt.Sprintf("%064x", n) }
		type wheel struct {
			tags           string
			size, hash     int
			requiresPython string
			yanked         bool
			noSize         bool
			simpleYanked   bool // yanked in the Simple index alone
		}
		wh := func(tags string, size, hash int, requiresPython ...string) wheel {
			return wheel{tags: tags, size: size, hash: hash, requiresPython: strings.Join(requiresPython, "")}
		}
		yanked := func(w wheel) wheel { w.yanked = true; return w }
		pkgs := map[string][]wheel{
			// Another architecture's or Python's wheel is bigger: not the one pip takes.
			"archpkg": {wh(best, kb, 1), wh(otherArch, 5*mb, 2)},
			"pypkg":   {wh(best, kb, 1), wh(otherPython, 5*mb, 2)},
			"bothpkg": {wh("py3-none-any", kb, 1), wh(otherArch, 5*mb, 2), wh(otherPython, 5*mb, 3)},
			// pip prefers this platform's wheel over a pure one: its size counts.
			"bigpkg": {wh(best, 5*mb, 1), wh("py3-none-any", kb, 2)},
			"anypkg": {wh("py3-none-any", 5*mb, 1)},
			// One this Python can't run (requires_python) isn't taken.
			"rppkg": {wh(best, 5*mb, 1, ">=99"), wh("py3-none-any", kb, 2)},
			// One whose hash the lockfile doesn't have isn't taken.
			"hashpkg": {wh(best, 5*mb, 3), wh("py3-none-any", kb, 1)},
			// The higher build number wins.
			"buildpkg":  {wh("1-"+best, 5*mb, 1), wh("2-"+best, kb, 2)},
			"build2pkg": {wh("2-"+best, 5*mb, 1), wh("1-"+best, kb, 2)},
			// None this Python can take: the size is unknown, so pip decides.
			"nonepkg": {wh(otherArch, 5*mb, 1)},
			// pip ranks a yanked file below the others, but takes it when
			// it's all there is for the pin.
			"yankpkg":    {yanked(wh(best, 5*mb, 1)), wh("py3-none-any", kb, 2)},
			"allyankpkg": {yanked(wh(best, 5*mb, 1)), yanked(wh("py3-none-any", kb, 2))},
			// pip's tags (TargetPython), not packaging's sys_tags.
			"pippkg": {wh("bark3-none-any", 5*mb, 1), wh(best, kb, 2)},
			// Two files equally ranked: pip's resolver tries the last the
			// Simple index lists first (the JSON API lists them the other way).
			"tiepkg":  {wh(best, 5*mb, 1), wh(best+".linux_other", kb, 2)},
			"tie2pkg": {wh(best+".linux_other", kb, 2), wh(best, 5*mb, 1)},
			// The index's own word decides once it's read: there the last
			// is yanked, so pip takes the first.
			"yank2pkg": {wh(best, 5*mb, 1), {tags: best + ".linux_other", size: kb, hash: 2, simpleYanked: true}},
			// The pin spelled 1.0.0: PyPI has no release by that name (no
			// JSON), the index's 1.0 is the same version to pip.
			"spellpkg": {wh(best, 5*mb, 1)},
			// Equally ranked, the same size: no need for the index's order.
			"tie3pkg": {wh(best, kb, 1), wh(best+".linux_other", kb, 2)},
			// The index lists every version: only the pinned one's count.
			"verpkg": {wh("py3-none-any", kb, 1), {tags: "2.0", size: 5 * mb, hash: 2}},
			// The index doesn't give the size of the one pip picks: unknown.
			"nosizepkg": {{tags: best, size: 5 * mb, hash: 1, noSize: true}, wh("py3-none-any", kb, 2)},
		}
		var lines []string
		for name, wheels := range pkgs {
			var files, urls []string
			for _, w := range wheels {
				rp := "null"
				if w.requiresPython != "" {
					rp = `"` + w.requiresPython + `"`
				}
				filename := name + "-1.0-" + w.tags + ".whl"
				if w.tags == "2.0" {
					filename = name + "-2.0-py3-none-any.whl"
				}
				size := fmt.Sprintf(`, "size": %d`, w.size)
				if w.noSize {
					size = ""
				}
				files = append(files, fmt.Sprintf(`{"filename": "%s", "hashes": {"sha256": "%s"}, "requires-python": %s, "yanked": %t%s}`,
					filename, hash(w.hash), rp, w.yanked || w.simpleYanked, size))
				urls = append([]string{fmt.Sprintf(`{"filename": "%s", "packagetype": "bdist_wheel", "digests": {"sha256": "%s"}, "requires_python": %s, "yanked": %t%s}`,
					filename, hash(w.hash), rp, w.yanked, size)}, urls...)
			}
			files = append(files, fmt.Sprintf(`{"filename": "%s-1.0.tar.gz", "hashes": {"sha256": "%s"}, "size": %d}`, name, hash(1), 50*mb))
			urls = append(urls, fmt.Sprintf(`{"filename": "%s-1.0.tar.gz", "packagetype": "sdist", "digests": {"sha256": "%s"}, "size": %d}`, name, hash(1), 50*mb))
			require.NoError(t, os.WriteFile(filepath.Join(tarballs, "pypi", name+".simple.json"), []byte(`{"meta": {"api-version": "1.1"}, "files": [`+strings.Join(files, ", ")+`]}`), 0o644))
			version := "1.0"
			if name == "spellpkg" {
				version = "1.0.0"
			} else {
				require.NoError(t, os.WriteFile(filepath.Join(tarballs, "pypi", name+".json"), []byte(`{"urls": [`+strings.Join(urls, ", ")+`]}`), 0o644))
			}
			lines = append(lines, "'pypi "+name+"=="+version+" sha256:"+hash(1)+" sha256:"+hash(2)+"'")
		}
		bark := "printf '%s\\n' " + strings.Join(lines, " ") + "\n"

		res := run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.Equal(t, []string{"archpkg==1.0", "bothpkg==1.0", "buildpkg==1.0", "hashpkg==1.0", "nonepkg==1.0", "nosizepkg==1.0", "pypkg==1.0", "rppkg==1.0", "tie3pkg==1.0", "tiepkg==1.0", "verpkg==1.0", "yankpkg==1.0"},
			pipInstalled(t, res), res.out)
		for _, name := range []string{"bigpkg", "anypkg", "build2pkg", "allyankpkg", "pippkg", "tie2pkg", "yank2pkg"} {
			assert.Contains(t, res.out, name+"==1.0 (5 MB) left out")
		}
		assert.Contains(t, res.out, "spellpkg==1.0.0 (5 MB) left out")
		queries, err := os.ReadFile(filepath.Join(tarballs, "size.log"))
		require.NoError(t, err)
		assert.NotContains(t, string(queries), "python3 -c", "sizes come from pip's environment, not python3")
		// The pinned version's files; the whole index only to break a tie,
		// or when they tell nothing.
		fetched, err := os.ReadFile(filepath.Join(tarballs, "urls.log"))
		require.NoError(t, err)
		var simple []string
		for u := range strings.SplitSeq(strings.TrimSpace(string(fetched)), "\n") {
			if strings.HasPrefix(u, "https://pypi.org/simple/") {
				simple = append(simple, u)
			} else {
				assert.Regexp(t, `^https://pypi\.org/pypi/[a-z0-9]+/1\.0(\.0)?/json$`, u)
			}
		}
		slices.Sort(simple)
		assert.Equal(t, []string{"https://pypi.org/simple/nonepkg/", "https://pypi.org/simple/spellpkg/", "https://pypi.org/simple/tie2pkg/", "https://pypi.org/simple/tiepkg/", "https://pypi.org/simple/yank2pkg/"}, simple)

		// pip before 23.3: TargetPython's get_tags.
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "oldpip"), nil, 0o644))
		res = run(t, tarballs, "printf '%s\\n' 'pypi pippkg==1.0 sha256:"+hash(1)+" sha256:"+hash(2)+"'\n", []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.Contains(t, res.out, "pippkg==1.0 (5 MB) left out")
		require.NoError(t, os.Remove(filepath.Join(tarballs, "oldpip")))

		// All over the cap: no .venv made in the checkout.
		res = run(t, tarballs, "printf '%s\\n' 'pypi bigpkg==1.0 sha256:"+hash(1)+"' 'pypi anypkg==1.0 sha256:"+hash(1)+"'\n", []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.NoDirExists(t, filepath.Join(res.checkout, ".venv"))
		assert.NotContains(t, res.out, "installing")
	})

	t.Run("no pip environment: no .venv left in the checkout", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "nopip"), nil, 0o644))
		res := run(t, tarballs, "printf '%s\\n' 'pypi requests==2.31.0 sha256:"+strings.Repeat("1", 64)+"'\n", nil, nil)
		assert.Contains(t, res.out, "couldn't make a Python environment")
		assert.NoDirExists(t, filepath.Join(res.checkout, ".venv"))
	})

	t.Run("a wheel of a size the registry didn't give, held to the cap once fetched", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		const mb = 1 << 20
		require.NoError(t, os.MkdirAll(filepath.Join(tarballs, "wheels"), 0o755))
		for name, n := range map[string]int{"big-1.0-py3-none-any.whl": mb + 1, "exact-1.0-py3-none-any.whl": mb} {
			require.NoError(t, os.WriteFile(filepath.Join(tarballs, "wheels", name), make([]byte, n), 0o644))
		}
		// No sizes file: pypi_size can't tell any of them.
		h := "sha256:" + strings.Repeat("1", 64)
		bark := "printf '%s\\n' 'pypi big==1.0 " + h + "' 'pypi exact==1.0 " + h + "' 'pypi small==1.0 " + h + "'\n"
		// A cap of 1 MB: big's wheel is a byte over, exact's is the cap.
		assert.Equal(t, []string{"exact==1.0", "small==1.0"}, pipInstalled(t, run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)))
		assert.Equal(t, []string{"big==1.0", "exact==1.0", "small==1.0"}, pipInstalled(t, run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=0"}, nil)), "0: no cap")
	})

	t.Run("unpacking: links in a read-only directory, and over ten times the cap", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		yarnDist(t, tarballs)
		const mb = 1 << 20
		pad := func(n int) func(string) {
			return func(pkg string) { require.NoError(t, os.WriteFile(filepath.Join(pkg, "pad"), make([]byte, n), 0o644)) }
		}
		readOnly := packTarball(t, tarballs, "ro", func(pkg string) {
			require.NoError(t, os.MkdirAll(filepath.Join(pkg, "dir"), 0o755))
			require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(pkg, "dir/link")))
			require.NoError(t, os.Chmod(filepath.Join(pkg, "dir"), 0o555))
			t.Cleanup(func() { _ = os.Chmod(filepath.Join(pkg, "dir"), 0o755) })
		})
		under, over := packTarball(t, tarballs, "under", pad(9*mb)), packTarball(t, tarballs, "over", pad(11*mb))
		zipUnder, zipOver := packYarnZip(t, tarballs, "zipunder", 9*mb), packYarnZip(t, tarballs, "zipover", 11*mb)
		require.NoError(t, os.WriteFile(filepath.Join(tarballs, "unpacked"), []byte("torch-2.3.0-py3-none-any.whl 10485761\n"), 0o644))
		h := "sha256:" + strings.Repeat("1", 64)
		bark := "printf '%s\\n' 'npm ro@1.0.0 " + readOnly + "' 'npm under@1.0.0 " + under + "' 'npm over@1.0.0 " + over + "'" +
			" 'pypi requests==2.31.0 " + h + "' 'pypi torch==2.3.0 " + h + "'\n"
		yarnBark := "printf '%s\\n' 'npm zipunder@1.0.0 yarn:" + zipUnder + "' 'npm zipover@1.0.0 yarn:" + zipOver + "'\n"
		yarnSetup := func(checkout string) {
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "package.json"), []byte(`{"packageManager": "yarn@3.4.1"}`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "yarn.lock"), []byte("__metadata:\n  version: 6\n  cacheKey: 8\n"), 0o644))
		}

		// A cap of 1 MB: up to 10 MB unpacked.
		res := run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/ro/package.json"))
		_, err := os.Lstat(filepath.Join(res.checkout, "node_modules/ro/dir/link"))
		assert.True(t, os.IsNotExist(err), "the link in the read-only directory is removed")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/under/package.json"))
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/over"))
		var installs []string
		for _, c := range res.calls {
			if strings.HasPrefix(c, "pip install ") {
				installs = append(installs, c[:strings.Index(c, " |")])
			}
		}
		assert.Equal(t, []string{"pip install requests==2.31.0 --hash=" + h + " torch==2.3.0 --hash=" + h, "pip install requests==2.31.0 --hash=" + h, "pip install torch==2.3.0 --hash=" + h},
			installs, "torch's wheel is removed, so installing it alone fails")
		assert.Equal(t, []string{"requests==2.31.0"}, pipInstalled(t, res))

		res = run(t, tarballs, yarnBark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, yarnSetup)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/zipunder/package.json"))
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/zipover"))

		res = run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=0"}, nil)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/over/package.json"), "0: no bound")
		res = run(t, tarballs, yarnBark, []string{"BARK_LIBRARY_MAX_SIZE=0"}, yarnSetup)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/zipover/package.json"), "0: no bound")
	})

	t.Run("unpacking: sparse entries and hard links count at the size they unpack to", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		const mb = 1 << 20
		pkg := tarEntry{name: "package/package.json", data: []byte(`{"name": "x"}`)}
		// A cap of 1 MB: up to 10 MB unpacked. Each tarball streams a few
		// KB at most.
		hashes := map[string]string{
			"sparseover":  writeTarGz(t, tarballs, "sparseover", pkg, tarEntry{name: "package/pad", sparse: 11 * mb, data: make([]byte, 512)}),
			"sparseunder": writeTarGz(t, tarballs, "sparseunder", pkg, tarEntry{name: "package/pad", sparse: 9 * mb, data: make([]byte, 512)}),
			// 3 MB stored once, linked three more times: 12 MB to read.
			"linksover": writeTarGz(t, tarballs, "linksover", pkg, tarEntry{name: "package/pad", data: make([]byte, 3*mb)},
				tarEntry{name: "package/a", link: "package/pad"}, tarEntry{name: "package/b", link: "package/pad"}, tarEntry{name: "package/c", link: "package/pad"}),
			"linksunder": writeTarGz(t, tarballs, "linksunder", pkg, tarEntry{name: "package/pad", data: make([]byte, 3*mb)},
				tarEntry{name: "package/a", link: "package/pad"}, tarEntry{name: "package/b", link: "package/pad"}),
			// A directory tar leaves unreadable can't hide what's in it.
			"locked": writeTarGz(t, tarballs, "locked", pkg, tarEntry{name: "package/hid/", dir: true, locked: true},
				tarEntry{name: "package/hid/pad", sparse: 11 * mb, data: make([]byte, 512)}),
			// A file name isn't read as a size.
			"newline": writeTarGz(t, tarballs, "newline", pkg, tarEntry{name: "package/a\n99999999 b", data: []byte("x")}),
		}
		var lines []string
		for name, h := range hashes {
			lines = append(lines, "'npm "+name+"@1.0.0 "+h+"'")
		}
		bark := "printf '%s\\n' " + strings.Join(lines, " ") + "\n"

		res := run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/sparseover"), "11 MB unpacked from a few KB")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/sparseunder/package.json"))
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/linksover"), "every link is read")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/linksunder/package.json"))
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/locked"), "its locked directory is measured too")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/newline/package.json"))
		st, err := os.Stat(filepath.Join(res.checkout, "node_modules/sparseunder/pad"))
		require.NoError(t, err)
		assert.EqualValues(t, 9*mb, st.Size(), "the tar the test made is sparse as written")

		res = run(t, tarballs, bark, []string{"BARK_LIBRARY_MAX_SIZE=0"}, nil)
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/sparseover/package.json"), "0: no bound")
		assert.FileExists(t, filepath.Join(res.checkout, "node_modules/linksover/package.json"), "0: no bound")
	})

	t.Run("a .venv and a node_modules link already there", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		zod := tarball(t, tarballs, "zod")
		elsewhere := t.TempDir()
		res := run(t, tarballs, "printf '%s\\n' 'npm zod@3.22.4 "+zod+"' 'pypi requests==2.31.0 sha256:"+strings.Repeat("1", 64)+"'\n", nil, func(checkout string) {
			require.NoError(t, os.MkdirAll(filepath.Join(checkout, ".venv/bin"), 0o755))
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(checkout, "node_modules")))
		})

		assert.Empty(t, res.calls)
		entries, _ := os.ReadDir(elsewhere)
		assert.Empty(t, entries)
	})

	t.Run("subproject dir= stages into each subproject and rejects traversal or links", func(t *testing.T) {
		t.Parallel()

		tarballs := t.TempDir()
		zod := tarball(t, tarballs, "zod")
		runner := tarball(t, tarballs, "@vitest/runner")
		elsewhere := t.TempDir()
		bark := "printf '%s\\n' " +
			"'npm zod@3.22.4 dir=apps/web " + zod + "' " +
			"'npm @vitest/runner@2.1.1 dir=apps/admin " + runner + "' " +
			"'npm zod@3.22.4 dir=../escape " + zod + "' " +
			"'npm zod@3.22.4 dir=/tmp " + zod + "' " +
			"'npm zod@3.22.4 dir=apps/link " + zod + "' " +
			"'npm zod@3.22.4 dir=apps/nm-link " + zod + "'\n"

		res := run(t, tarballs, bark, nil, func(checkout string) {
			require.NoError(t, os.MkdirAll(filepath.Join(checkout, "apps/web"), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Join(checkout, "apps/admin"), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Join(checkout, "apps/nm-link"), 0o755))
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(checkout, "apps/link")))
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(checkout, "apps/nm-link/node_modules")))
		})

		assert.FileExists(t, filepath.Join(res.checkout, "apps/web/node_modules/zod/package.json"))
		assert.FileExists(t, filepath.Join(res.checkout, "apps/admin/node_modules/@vitest/runner/package.json"))
		assert.NoDirExists(t, filepath.Join(res.checkout, "node_modules/zod"), "staged in subproject, not root")
		entries, _ := os.ReadDir(elsewhere)
		assert.Empty(t, entries, "never follows symlinks in dir or node_modules")
	})

	t.Run("a read-only directory left in the work directory", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 {
			t.Skip("root removes a read-only directory's files")
		}
		res := run(t, t.TempDir(), "printf '%s\\n' 'npm locked@1.0.0 sha512-"+strings.Repeat("Q", 86)+"=='\n", nil, nil)

		// run checks the work directory is gone.
		assert.Contains(t, res.calls, "locked: read-only", "the fake npm left the read-only directory")
		assert.Contains(t, res.out, "couldn't fetch locked@1.0.0")
	})

	t.Run("bark fails", func(t *testing.T) {
		t.Parallel()

		res := run(t, t.TempDir(), "exit 1\n", nil, nil)

		assert.Empty(t, res.calls)
	})
}

func TestInstallLibraryPackages_Crates(t *testing.T) {
	t.Parallel()

	script, err := filepath.Abs(".github/actions/install-library-packages.sh")
	require.NoError(t, err)

	// packCrate writes a gzipped tarball of <name>-<version>/ with entries
	// into dir and returns its sha256 hex digest.
	packCrate := func(t *testing.T, dir, name, version string, entries ...tarEntry) (string, string) {
		t.Helper()
		fileName := name + "-" + version + ".crate"
		tgz := writeTarGz(t, dir, name+"-"+version, entries...)
		_ = tgz
		src := filepath.Join(dir, name+"-"+version+".tgz")
		dst := filepath.Join(dir, fileName)
		require.NoError(t, os.Rename(src, dst))
		data, err := os.ReadFile(dst)
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		return dst, hex.EncodeToString(sum[:])
	}

	// fakeCurl handles HEAD (-I) returning Content-Length from
	// CRATES/sizes (or raw headers from CRATES/head.<filename>) and GET
	// writing CRATES/<filename> to -o <file> or stdout. Logs every call
	// with token, PWD, and any leftover crate.* entries in PWD.
	fakeCurl := "#!/bin/bash\n" +
		"echo \"curl $* | token=${GH_TOKEN:-} | pwd=$PWD\" >> LOGFILE\n" +
		"dirs=$(ls -d crate.* 2>/dev/null | grep -v '\\.err$' | wc -l | tr -d ' ')\n" +
		"[ \"${dirs:-0}\" -gt 1 ] && echo \"leftover: $dirs crate dirs\" >> LOGFILE\n" +
		"url=${@: -1}\n" +
		"file=${url##*/}\n" +
		"is_head=false; out=''; max=''\n" +
		"while [ $# -gt 0 ]; do\n" +
		"  case \"$1\" in\n" +
		"    -I|-fsSIL) is_head=true ;;\n" +
		"    -o) out=$2; shift ;;\n" +
		"    --max-filesize) max=$2; shift ;;\n" +
		"  esac\n" +
		"  shift\n" +
		"done\n" +
		"if [ \"$is_head\" = true ]; then\n" +
		"  errs=$(ls crate.*.err 2>/dev/null | wc -l | tr -d ' ')\n" +
		"  [ \"${errs:-0}\" -gt 0 ] && echo \"leftover: $errs err files\" >> LOGFILE\n" +
		"  if [ -f \"CRATES/head.$file\" ]; then cat \"CRATES/head.$file\"; exit 0; fi\n" +
		"  sz=$(awk -v f=\"$file\" '$1 == f { print $2 }' CRATES/sizes 2>/dev/null)\n" +
		"  printf 'HTTP/2 200\\r\\n'\n" +
		"  [ -n \"$sz\" ] && printf 'Content-Length: %s\\r\\n' \"$sz\"\n" +
		"  printf '\\r\\n'\n" +
		"  exit 0\n" +
		"fi\n" +
		"src=\"CRATES/$file\"\n" +
		"[ -f \"$src\" ] || exit 22\n" +
		"if [ -n \"$max\" ]; then\n" +
		"  actual=$(wc -c <\"$src\" | tr -d ' ')\n" +
		"  [ \"$actual\" -gt \"$max\" ] && exit 63\n" +
		"fi\n" +
		"if [ -n \"$out\" ]; then cp \"$src\" \"$out\"; else cat \"$src\" || exit 23; fi\n"

	runScript := func(t *testing.T, checkout string, env []string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", script)
		cmd.WaitDelay = 5 * time.Second
		cmd.Dir = checkout
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		require.NoError(t, ctx.Err(), "script timed out:\n%s", string(out))
		require.NoError(t, err, string(out))
		return string(out)
	}

	type result struct {
		calls     []string
		cargoHome string
		checkout  string
		out       string
	}
	run := func(t *testing.T, crates, bark string, env []string, setupCargo func(cargoHome string)) result {
		t.Helper()
		dir := t.TempDir()
		bin, checkout, cargoHome := filepath.Join(dir, "bin"), filepath.Join(dir, "checkout"), filepath.Join(dir, "cargo")
		require.NoError(t, os.MkdirAll(bin, 0o755))
		require.NoError(t, os.MkdirAll(checkout, 0o755))
		if setupCargo != nil {
			setupCargo(cargoHome)
		}
		log := filepath.Join(dir, "calls.log")
		require.NoError(t, os.WriteFile(filepath.Join(bin, "bark"), []byte("#!/bin/bash\n"+
			"n=$(cat \""+dir+"/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \""+dir+"/n\"\n"+bark), 0o755))
		fill := func(s string) []byte {
			return []byte(strings.NewReplacer("LOGFILE", log, "CRATES", crates).Replace(s))
		}
		require.NoError(t, os.WriteFile(filepath.Join(bin, "curl"), fill(fakeCurl), 0o755))

		out := runScript(t, checkout, append([]string{
			"PATH=" + bin + ":/usr/bin:/bin",
			"GH_TOKEN=secret",
			"PR_NUMBER=7",
			"RUNNER_TEMP=" + dir,
			"CARGO_HOME=" + cargoHome,
		}, env...))
		left, err := filepath.Glob(filepath.Join(dir, "bark-packages.*"))
		require.NoError(t, err)
		assert.Empty(t, left, "the work directory is removed on exit")

		var res result
		data, _ := os.ReadFile(log)
		for l := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			if l != "" {
				res.calls = append(res.calls, l)
			}
		}
		res.cargoHome = cargoHome
		res.checkout = checkout
		res.out = out
		return res
	}

	t.Run("fetches verified crate, strips links, writes cargo-ok", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, sum := packCrate(t, crates, "alpha", "1.2.3",
			tarEntry{name: "alpha-1.2.3/src/lib.rs", data: []byte("pub fn hi() {}\n")},
			tarEntry{name: "alpha-1.2.3/Cargo.toml", data: []byte("[package]\nname = \"alpha\"\nversion = \"1.2.3\"\n")},
		)
		// Also include a symlink in a second crate via tar.
		src := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(src, "beta-0.4.0/src"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "beta-0.4.0/src/lib.rs"), []byte("pub fn go() {}\n"), 0o644))
		require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(src, "beta-0.4.0/evil")))
		betaCrate := filepath.Join(crates, "beta-0.4.0.crate")
		out, err := exec.Command("tar", "-czf", betaCrate, "-C", src, "beta-0.4.0").CombinedOutput()
		require.NoError(t, err, string(out))
		betaBytes, err := os.ReadFile(betaCrate)
		require.NoError(t, err)
		betaSum := fmt.Sprintf("%x", sha256.Sum256(betaBytes))

		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' " +
			"'crate alpha@1.2.3 sha256:" + sum + "' " +
			"'crate beta@0.4.0 sha256:" + betaSum + "' " +
			"'crate unhashed@1.0.0' " +
			"'crate ../evil@1.0.0 sha256:" + sum + "'; fi\n"

		res := run(t, crates, bark, []string{"BARK_LIBRARY_WITHOUT_HASHES=true"}, nil)

		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/alpha-1.2.3/src/lib.rs"))
		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/alpha-1.2.3/.cargo-ok"))
		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/beta-0.4.0/src/lib.rs"))
		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/beta-0.4.0/.cargo-ok"))
		_, err = os.Lstat(filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/beta-0.4.0/evil"))
		assert.True(t, os.IsNotExist(err), "symlink removed")
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/unhashed-1.0.0"), "unhashed crate rejected even with BARK_LIBRARY_WITHOUT_HASHES=true")

		for _, c := range res.calls {
			if strings.HasPrefix(c, "leftover:") {
				t.Errorf("staging dir left behind between crates: %s", c)
				continue
			}
			assert.True(t, strings.HasPrefix(c, "curl -q "), "curl should get -q first: %s", c)
			assert.Contains(t, c, "| token= |", "no token: %s", c)
			assert.NotContains(t, c, "pwd="+res.checkout, "outside the checkout: %s", c)
		}
		joined := strings.Join(res.calls, "\n")
		assert.Contains(t, joined, "https://static.crates.io/crates/alpha/alpha-1.2.3.crate")
		assert.Contains(t, joined, "https://static.crates.io/crates/beta/beta-0.4.0.crate")
		assert.NotContains(t, joined, "unhashed")
		assert.NotContains(t, joined, "evil")
	})

	t.Run("rejects wrong sha256", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		packCrate(t, crates, "alpha", "1.2.3",
			tarEntry{name: "alpha-1.2.3/src/lib.rs", data: []byte("pub fn hi() {}\n")},
		)
		wrong := strings.Repeat("0", 64)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate alpha@1.2.3 sha256:" + wrong + "'; fi\n"

		res := run(t, crates, bark, nil, nil)
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/alpha-1.2.3"))
		assert.Contains(t, res.out, "doesn't match")
	})

	t.Run("rejects crate over max size", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, sum := packCrate(t, crates, "big", "1.0.0",
			tarEntry{name: "big-1.0.0/src/lib.rs", data: []byte("pub fn big() {}\n")},
		)
		require.NoError(t, os.WriteFile(filepath.Join(crates, "sizes"), fmt.Appendf(nil, "big-1.0.0.crate %d\n", 5*1048576), 0o644))
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate big@1.0.0 sha256:" + sum + "'; fi\n"

		res := run(t, crates, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/big-1.0.0"))
		assert.Contains(t, res.out, "over library-code-max-size")
		for _, c := range res.calls {
			assert.NotContains(t, c, " --max-time 60 ", "should be left out before the GET: %s", c)
		}
	})

	t.Run("redirect Content-Length does not block final response without one", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, sum := packCrate(t, crates, "redir", "1.0.0",
			tarEntry{name: "redir-1.0.0/src/lib.rs", data: []byte("pub fn ok() {}\n")},
		)
		head := "HTTP/2 302\r\nContent-Length: 999999999\r\nLocation: https://static.crates.io/crates/redir/redir-1.0.0.crate\r\n\r\n" +
			"HTTP/2 200\r\nContent-Type: application/gzip\r\n\r\n"
		require.NoError(t, os.WriteFile(filepath.Join(crates, "head.redir-1.0.0.crate"), []byte(head), 0o644))
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate redir@1.0.0 sha256:" + sum + "'; fi\n"

		res := run(t, crates, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/redir-1.0.0/src/lib.rs"))
		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/redir-1.0.0/.cargo-ok"))
	})

	t.Run("failed HEAD with large Content-Length does not skip crate", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, sum := packCrate(t, crates, "failhead", "1.0.0",
			tarEntry{name: "failhead-1.0.0/src/lib.rs", data: []byte("pub fn ok() {}\n")},
		)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate failhead@1.0.0 sha256:" + sum + "'; fi\n"

		dir := t.TempDir()
		bin, checkout, cargoHome := filepath.Join(dir, "bin"), filepath.Join(dir, "checkout"), filepath.Join(dir, "cargo")
		require.NoError(t, os.MkdirAll(bin, 0o755))
		require.NoError(t, os.MkdirAll(checkout, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "bark"), []byte("#!/bin/bash\n"+
			"n=$(cat \""+dir+"/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \""+dir+"/n\"\n"+bark), 0o755))
		failHeadCurl := "#!/bin/bash\n" +
			"for a in \"$@\"; do [ \"$a\" = -I ] || [ \"$a\" = -fsSIL ] && { printf 'HTTP/2 200\\r\\nContent-Length: 999999999\\r\\n\\r\\n'; exit 22; }; done\n" +
			"cat \"" + filepath.Join(crates, "failhead-1.0.0.crate") + "\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "curl"), []byte(failHeadCurl), 0o755))

		runScript(t, checkout, []string{
			"PATH=" + bin + ":/usr/bin:/bin",
			"GH_TOKEN=secret",
			"PR_NUMBER=7",
			"RUNNER_TEMP=" + dir,
			"CARGO_HOME=" + cargoHome,
			"BARK_LIBRARY_MAX_SIZE=1",
		})
		assert.FileExists(t, filepath.Join(cargoHome, "registry/src/index.crates.io-bark/failhead-1.0.0/.cargo-ok"))
	})

	t.Run("rejects streamed GET over max size when Content-Length is omitted", func(t *testing.T) {
		t.Parallel()

		// Larger than 1 MB cap plus typical pipe buffer (32 * 64 KB = 2 MB of
		// spaces) so the writer hits EPIPE before finishing when the pipe
		// bounds the GET.
		bigData := bytes.Repeat([]byte(" "), 32*65536)
		sum := fmt.Sprintf("%x", sha256.Sum256(bigData))
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate stream@1.0.0 sha256:" + sum + "'; fi\n"

		dir := t.TempDir()
		finished := filepath.Join(dir, "curl-finished")
		bin, checkout, cargoHome := filepath.Join(dir, "bin"), filepath.Join(dir, "checkout"), filepath.Join(dir, "cargo")
		require.NoError(t, os.MkdirAll(bin, 0o755))
		require.NoError(t, os.MkdirAll(checkout, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "bark"), []byte("#!/bin/bash\n"+
			"n=$(cat \""+dir+"/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \""+dir+"/n\"\n"+bark), 0o755))
		// Use bash builtins rather than cat/head/dd/yes: Ubuntu 26.04's uutils
		// cat exits 0 on a broken pipe.
		streamCurl := "#!/bin/bash\n" +
			"for a in \"$@\"; do [ \"$a\" = -I ] || [ \"$a\" = -fsSIL ] && { printf 'HTTP/2 200\\r\\n\\r\\n'; exit 0; }; done\n" +
			"s=$(printf '%65536s' '')\n" +
			"for ((i = 0; i < 32; i++)); do printf %s \"$s\" || exit 23; done\n" +
			"touch \"" + finished + "\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "curl"), []byte(streamCurl), 0o755))

		out := runScript(t, checkout, []string{
			"PATH=" + bin + ":/usr/bin:/bin",
			"GH_TOKEN=secret",
			"PR_NUMBER=7",
			"RUNNER_TEMP=" + dir,
			"CARGO_HOME=" + cargoHome,
			"BARK_LIBRARY_MAX_SIZE=1",
		})
		assert.NoFileExists(t, finished, "pipe should cut curl off before it finishes writing")
		assert.NoDirExists(t, filepath.Join(cargoHome, "registry/src/index.crates.io-bark/stream-1.0.0"))
		assert.Contains(t, out, "over library-code-max-size")
	})

	t.Run("rejects crate with FIFO entry including .cargo-ok", func(t *testing.T) {
		t.Parallel()

		if _, err := exec.LookPath("mkfifo"); err != nil {
			t.Skip("needs mkfifo")
		}
		crates := t.TempDir()
		src := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(src, "fifo-1.0.0/src"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "fifo-1.0.0/src/lib.rs"), []byte("pub fn hi() {}\n"), 0o644))
		require.NoError(t, exec.Command("mkfifo", filepath.Join(src, "fifo-1.0.0/.cargo-ok")).Run())
		cratePath := filepath.Join(crates, "fifo-1.0.0.crate")
		out, err := exec.Command("tar", "-czf", cratePath, "-C", src, "fifo-1.0.0").CombinedOutput()
		require.NoError(t, err, string(out))
		data, err := os.ReadFile(cratePath)
		require.NoError(t, err)
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate fifo@1.0.0 sha256:" + sum + "'; fi\n"

		res := run(t, crates, bark, nil, nil)
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/fifo-1.0.0"))
		assert.Contains(t, res.out, "special file")
	})

	t.Run("cleans up staging dir after rejected and accepted crates", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, okSum := packCrate(t, crates, "good", "1.0.0",
			tarEntry{name: "good-1.0.0/src/lib.rs", data: []byte("pub fn ok() {}\n")},
		)
		packCrate(t, crates, "bad", "1.0.0",
			tarEntry{name: "bad-1.0.0/src/lib.rs", data: []byte("pub fn bad() {}\n")},
		)
		wrong := strings.Repeat("0", 64)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate bad@1.0.0 sha256:" + wrong + "' 'crate good@1.0.0 sha256:" + okSum + "'; fi\n"

		res := run(t, crates, bark, nil, nil)
		assert.FileExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/good-1.0.0/.cargo-ok"))
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/bad-1.0.0"))
		for _, c := range res.calls {
			assert.NotContains(t, c, "leftover:", "staging dir leaked: %s", c)
		}
		entries, err := os.ReadDir(filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark"))
		require.NoError(t, err)
		for _, e := range entries {
			assert.False(t, strings.HasPrefix(e.Name(), ".bark-stage."), "hidden stage dir left behind: %s", e.Name())
		}
	})

	t.Run("cleans up hidden stage dir when final mv fails", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, sum := packCrate(t, crates, "racy", "1.0.0",
			tarEntry{name: "racy-1.0.0/src/lib.rs", data: []byte("pub fn hi() {}\n")},
		)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate racy@1.0.0 sha256:" + sum + "'; fi\n"

		dir := t.TempDir()
		bin, checkout, cargoHome := filepath.Join(dir, "bin"), filepath.Join(dir, "checkout"), filepath.Join(dir, "cargo")
		regDir := filepath.Join(cargoHome, "registry/src/index.crates.io-bark")
		require.NoError(t, os.MkdirAll(bin, 0o755))
		require.NoError(t, os.MkdirAll(checkout, 0o755))
		require.NoError(t, os.MkdirAll(regDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "bark"), []byte("#!/bin/bash\n"+
			"n=$(cat \""+dir+"/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \""+dir+"/n\"\n"+bark), 0o755))
		fill := func(s string) []byte {
			return []byte(strings.NewReplacer("LOGFILE", filepath.Join(dir, "calls.log"), "CRATES", crates).Replace(s))
		}
		require.NoError(t, os.WriteFile(filepath.Join(bin, "curl"), fill(fakeCurl), 0o755))
		// Wrap mv so the cross-dir move into .bark-stage.* succeeds, then the
		// final same-dir rename to racy-1.0.0 fails.
		rejected := filepath.Join(dir, "mv-rejected")
		realMv, err := exec.LookPath("mv")
		require.NoError(t, err)
		fakeMv := "#!/bin/bash\n" +
			"if [[ \"${@: -1}\" == */index.crates.io-bark/racy-1.0.0 ]]; then touch \"" + rejected + "\"; exit 1; fi\n" +
			"exec \"" + realMv + "\" \"$@\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "mv"), []byte(fakeMv), 0o755))

		out := runScript(t, checkout, []string{
			"PATH=" + bin + ":/usr/bin:/bin",
			"GH_TOKEN=secret",
			"PR_NUMBER=7",
			"RUNNER_TEMP=" + dir,
			"CARGO_HOME=" + cargoHome,
		})
		assert.FileExists(t, rejected, "fake mv should have rejected the final rename")
		assert.Contains(t, out, "racy@1.0.0: couldn't install it; left out")
		assert.NoDirExists(t, filepath.Join(regDir, "racy-1.0.0"))
		entries, err := os.ReadDir(regDir)
		require.NoError(t, err)
		for _, e := range entries {
			assert.False(t, strings.HasPrefix(e.Name(), ".bark-stage."), "hidden stage dir left behind: %s", e.Name())
		}
	})

	t.Run("rejects unsafe tar paths", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, absSum := packCrate(t, crates, "abs", "1.0.0",
			tarEntry{name: "/etc/passwd", data: []byte("x")},
		)
		_, dotdotSum := packCrate(t, crates, "dotdot", "1.0.0",
			tarEntry{name: "dotdot-1.0.0/../escape", data: []byte("x")},
		)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' " +
			"'crate abs@1.0.0 sha256:" + absSum + "' " +
			"'crate dotdot@1.0.0 sha256:" + dotdotSum + "'; fi\n"

		res := run(t, crates, bark, nil, nil)
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/abs-1.0.0"))
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/dotdot-1.0.0"))
	})

	t.Run("rejects sparse crate unpacking over ten times max size", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		_, sum := packCrate(t, crates, "bomb", "1.0.0",
			tarEntry{name: "bomb-1.0.0/huge", data: []byte("a"), sparse: 12 * 1048576},
		)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate bomb@1.0.0 sha256:" + sum + "'; fi\n"

		res := run(t, crates, bark, []string{"BARK_LIBRARY_MAX_SIZE=1"}, nil)
		assert.NoDirExists(t, filepath.Join(res.cargoHome, "registry/src/index.crates.io-bark/bomb-1.0.0"))
		assert.Contains(t, res.out, "over ten times library-code-max-size")
	})

	t.Run("leaves symlinked registry dir alone", func(t *testing.T) {
		t.Parallel()

		crates := t.TempDir()
		outside := t.TempDir()
		_, sum := packCrate(t, crates, "alpha", "1.2.3",
			tarEntry{name: "alpha-1.2.3/src/lib.rs", data: []byte("pub fn hi() {}\n")},
		)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate alpha@1.2.3 sha256:" + sum + "'; fi\n"

		res := run(t, crates, bark, nil, func(cargoHome string) {
			require.NoError(t, os.MkdirAll(filepath.Join(cargoHome, "registry/src"), 0o755))
			require.NoError(t, os.Symlink(outside, filepath.Join(cargoHome, "registry/src/index.crates.io-bark")))
		})
		assert.NoDirExists(t, filepath.Join(outside, "alpha-1.2.3"))
		assert.Empty(t, res.calls, "should not even fetch when target path is unsafe")
	})

	t.Run("unwritable registry dir logs error and exits 0", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 {
			t.Skip("root writes to a read-only directory")
		}
		crates := t.TempDir()
		_, sum := packCrate(t, crates, "alpha", "1.2.3",
			tarEntry{name: "alpha-1.2.3/src/lib.rs", data: []byte("pub fn hi() {}\n")},
		)
		bark := "if [ \"$n\" = 1 ]; then printf '%s\\n' 'crate alpha@1.2.3 sha256:" + sum + "'; fi\n"

		var regDir string
		res := run(t, crates, bark, nil, func(cargoHome string) {
			regDir = filepath.Join(cargoHome, "registry/src/index.crates.io-bark")
			require.NoError(t, os.MkdirAll(regDir, 0o755))
			require.NoError(t, os.Chmod(regDir, 0o555))
		})
		t.Cleanup(func() { _ = os.Chmod(regDir, 0o755) })

		assert.NoDirExists(t, filepath.Join(regDir, "alpha-1.2.3"))
		assert.Contains(t, res.out, "alpha@1.2.3: couldn't install it; left out")
	})
}

// tarEntry is an entry writeTarGz writes: a file with data, a hard link to
// link, a directory (dir) that tar leaves with no permissions (locked), or,
// with sparse set, an old GNU sparse file of sparse bytes whose data is
// stored at its start.
type tarEntry struct {
	name, link  string
	data        []byte
	sparse      int
	dir, locked bool
}

// writeTarGz writes the entries as dir/<name>.tgz, in the old GNU format
// (archive/tar writes no sparse files), and returns its integrity.
func writeTarGz(t *testing.T, dir, name string, entries ...tarEntry) string {
	t.Helper()
	octal := func(h []byte, at, width int, n int64) {
		copy(h[at:at+width], fmt.Sprintf("%0*o\x00", width-1, n))
	}
	var raw bytes.Buffer
	for _, e := range entries {
		h := make([]byte, 512)
		copy(h, e.name)
		mode := int64(0o644)
		if e.dir {
			mode = 0o755
		}
		if e.locked {
			mode = 0
		}
		octal(h, 100, 8, mode)
		octal(h, 108, 8, 0)
		octal(h, 116, 8, 0)
		octal(h, 124, 12, int64(len(e.data)))
		octal(h, 136, 12, 0)
		h[156] = '0'
		switch {
		case e.dir:
			h[156] = '5'
		case e.link != "":
			h[156] = '1'
			copy(h[157:], e.link)
		case e.sparse > 0:
			h[156] = 'S'
			octal(h, 386, 12, 0)                  // the stored region's offset
			octal(h, 398, 12, int64(len(e.data))) // and length
			// GNU tar ends the file at the last region: an empty one at
			// its end makes the trailing hole.
			octal(h, 410, 12, int64(e.sparse))
			octal(h, 422, 12, 0)
			octal(h, 483, 12, int64(e.sparse)) // the file's size
		}
		copy(h[257:], "ustar  \x00")
		copy(h[148:156], "        ")
		sum := 0
		for _, b := range h {
			sum += int(b)
		}
		copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
		raw.Write(h)
		raw.Write(e.data)
		raw.Write(make([]byte, (512-len(e.data)%512)%512))
	}
	raw.Write(make([]byte, 1024))

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, err := zw.Write(raw.Bytes())
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".tgz"), gz.Bytes(), 0o644))
	sum := sha512.Sum512(gz.Bytes())
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}
