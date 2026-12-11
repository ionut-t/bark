package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// step is the part of an action or workflow step these tests read.
type step struct {
	Name string `yaml:"name"`
	ID   string `yaml:"id"`
	If   string `yaml:"if"`
	Run  string `yaml:"run"`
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
	}
	for name, step := range scripts {
		run := step.run
		start := strings.Index(run, "PROVIDER=$(bash ")
		log := `echo "Provider: $PROVIDER, model: $BARK_MODEL"`
		end := strings.Index(run, log)
		require.True(t, start >= 0 && end > start, name)
		script := run[start : end+len(log)]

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
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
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
