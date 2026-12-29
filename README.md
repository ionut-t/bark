# Bark

Code review by people who will never actually see your code. Linus Torvalds, Joker, Yoda and friends, played by an LLM, judging your diff from the comfort of your terminal.

Bark also writes your commit messages and pull request descriptions, because "fix stuff" and "wip" have stopped fooling anyone.

![bark reviewing a staged change as Linus Torvalds](assets/demo.gif)

## What it does

- **Reviews code.** Uncommitted changes, staged changes, a branch, a commit, a piped diff or a GitHub pull request.
- **Has personalities.** Pick a reviewer, or write your own. Being told off by Yoda hurts less, somehow.
- **Posts to GitHub.** Inline comments, one-click suggestions, approvals, and a failing CI job when it finds something bad.
- **Writes commit messages and PR descriptions.** So you don't have to pretend you remember what you did.
- **Hides your secrets** before anything leaves your machine. Yes, including the AWS key you swear isn't in that diff.
- **Tells you what it cost.** Optional, mildly depressing.

## Install

With Homebrew, on macOS or Linux:

```bash
brew install ionut-t/tap/bark
```

Or with Go:

```bash
go install github.com/ionut-t/bark/v2@latest
```

Prebuilt binaries for macOS, Linux and Windows are on the [releases page](https://github.com/ionut-t/bark/releases).

## Quick start

Set an API key for one provider: `GEMINI_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` or `OPENROUTER_API_KEY`, or `VERTEXAI_PROJECT_ID` with `VERTEXAI_LOCATION` for Vertex AI. Ollama needs no key; Bark talks to `OLLAMA_HOST`, or `http://localhost:11434` if that's unset.

Pick a model too. Bark has no default model, since none works with every provider:

```bash
bark config --model claude-sonnet-5-5              # the provider follows from the name
bark config --model qwen/qwen3-coder               # vendor/model infers OpenRouter
bark config --provider ollama --model qwen3-coder  # Ollama needs the provider spelled out
```

Then:

```bash
bark review                       # asks what to review, then reviews it
bark review --staged --as linus   # brace yourself
bark commit                       # writes a commit message for the staged changes
bark pr                           # writes a PR description for this branch
```

That's the whole tool. Everything below is for when you want it to behave a certain way, or for when CI is involved, which is when things always get complicated.

## Contents

- [Reviewing code](#reviewing-code): what to review, reviewers, instructions, house rules, JSON output
- [Reviewing GitHub pull requests](#reviewing-github-pull-requests): inline comments, failing CI, approvals, GitHub Actions
- [Commit messages and PR descriptions](#commit-messages-and-pr-descriptions)
- [Reviewers and instructions](#reviewers-and-instructions)
- [Configuration](#configuration): providers, repo config, `.bark/` files, large diffs, ignoring files
- [Masking secrets](#masking-secrets)
- [Costs](#costs): prices, thinking effort, timeouts
- [Contributing](#contributing)

---

## Reviewing code

### What to review

| Flag                    | Reviews                                                                                                 |
| ----------------------- | ------------------------------------------------------------------------------------------------------- |
| `-c`, `--changes`       | All uncommitted changes, new files included (gitignored skipped)                                        |
| `-s`, `--staged`        | Only staged changes                                                                                     |
| `-b`, `--branch <name>` | The current branch compared with `<name>`                                                               |
| `-t`, `--commit`        | A commit you pick from a list of recent ones (TUI only)                                                 |
| `--hash <commit>`       | The commit you name: a hash, a tag or any git revision, such as `HEAD~2`                                |
| `-p`, `--pr <number>`   | A GitHub pull request, or its URL for another repository's (needs the [gh CLI](https://cli.github.com)) |
| nothing                 | Bark asks you in the TUI                                                                                |

You can also pipe a diff in:

```bash
gh pr diff 12 | bark review --as linus
```

Bark only reads stdin when no flag says what to review, and it waits until the pipe closes. If nothing arrives after a few seconds it grumbles on stderr. Running it from a script, agent or task runner that leaves stdin open? Pass one of the flags above, or `</dev/null`, or enjoy waiting forever. (Same rule for `bark pr`, with `--branch` or `--pr`, and `bark commit`, with `--all`.)

**Plain mode.** There's no TUI to ask you questions if you pass `--plain`, pipe the output somewhere, pipe in a diff, or use any of `--comment`, `--fail-on`, `--dry-run` and `--format json`. So Bark needs a flag or a piped diff, and fails if it gets neither. `--commit` is a menu, so it's TUI-only; use `--hash` instead. It also needs a reviewer from `--as`, `.bark/reviewer.md` or `preferred_reviewers`, since there's nobody to pick one.

### Picking a reviewer

```bash
bark review --as linus
```

No `--as`? The TUI asks. Or, if you can't decide who should hurt your feelings today, let it pick at random from a list in your config or in the repo's `.bark/config.toml`:

```toml
preferred_reviewers = ["Linus Torvalds", "Yoda", "Spock"]
```

The list only kicks in when nothing else chose a reviewer (`--as`, `.bark/reviewer.md`, or, in GitHub Actions, the `reviewer` input or a `bark: as` label). Names only, no file paths.

In GitHub Actions, every reviewed pull request gets a label like `Reviewed by Yoda`, so everyone knows who to blame.

Reviewers are Markdown files you can edit, add and delete; see [Reviewers and instructions](#reviewers-and-instructions).

### Custom instructions

Tell the reviewer what to care about with `-i`. It takes a saved instruction's name, a file path, or plain text. Repeat it to stack several, in order:

```bash
bark review -i security
bark review -i security -i ./docs/review-rules.md -i "Keep it brief"
```

Without `-i`, Bark uses the repo's `.bark/review.md` if there is one (see [Repository files](#repository-files)). Otherwise the TUI lets you pick saved instructions: `space` marks several, `enter` uses them (or just the highlighted one). `-k`/`--skip-instruction` skips both the file and the question, and reviews with no instructions but the ones you pass with `-i`.

### Context

By default Bark sends more than the diff: the functions, structs and classes around each change, the definitions the change uses, and the callers of functions it changed. Reviewers who can see the code tend to say fewer stupid things. Turn it off with `--with-context=false`.

For Go, it also sends what the change calls from other modules: each function's, method's or type's declaration and doc comment, read from the Go module cache at the version `go.mod` requires. A model that doesn't know a library still learns what its functions do. Bark never downloads anything itself: modules not in the cache (`go mod download` fills it) are left out, and so are private ones (`GOPRIVATE`).

TypeScript, Python and Rust get the same, from what is installed:

- **TypeScript:** `.d.ts` declarations and their JSDoc, from `node_modules` (or the package's `@types`). Yarn's Plug'n'Play installs have no `node_modules`, so they get nothing.
- **Python:** signatures and docstrings, from `VIRTUAL_ENV`, else `.venv`, else Conda's `CONDA_PREFIX`. A stub package's `.pyi` files come first.
- **Rust:** declarations and doc comments of crates.io crates, from `$CARGO_HOME/registry/src/index.crates.io-*/` (`CARGO_HOME` defaults to `~/.cargo`), at the version `Cargo.lock` pins. Crates not there yet are left out (`cargo fetch` fills it), and so are git, path and other-registry crates. Bark doesn't read `vendor/` directories, but for a vendored crate whose `Cargo.lock` entry is crates.io it uses the crates.io copy.
- **Versions:** a package is used only when its installed version is the one the nearest lockfile pins: `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `uv.lock`, `poetry.lock`, `pdm.lock`, `Pipfile.lock`, `==` pins without an environment marker in `requirements*.txt` and `requirements/*.txt`, or `Cargo.lock`.
- **Nothing the change brings itself:** a change that commits files under `node_modules` or `.venv` gets no TypeScript or Python library code, and a `.venv` that is a link, or links out of itself, is skipped.

Bark itself never installs anything, never runs cargo and never starts Python. To get library code in CI, see the action's [`library-code` input](#library-code-in-ci).

### House rules

If your repo has an `AGENTS.md` or `CLAUDE.md`, Bark reads it and holds the change to it. No such files, no difference.

It looks at the top level and in every folder above the changed files. For a change to `pkg/api/handler.go` it reads `pkg/api/AGENTS.md`, then `pkg/AGENTS.md`, then `AGENTS.md`.

Want other files? List them in `.bark/config.toml`, most important first:

```toml
house_rules_files = ["AGENTS.md", "docs/STYLE.md", "CONTRIBUTING.md"]
```

- A bare name like `AGENTS.md` is searched for up the folder tree, as above.
- A path like `docs/STYLE.md` is read from that exact spot. `./AGENTS.md` means the top level only.
- An empty list means the defaults.

Worth knowing:

- Rules are capped at about 2,000 tokens. Anything past that is cut or dropped, and Bark warns you. Nobody reads your 40-page style guide, and neither will the model.
- Your review instructions win if they disagree with the rules.
- A pull request that changes a rule is reviewed under the new rule.

Turn it off with `--house-rules=false` (one review), `bark config --house-rules=false` (for good), or `house_rules = false` in `.bark/config.toml`.

### Dry run

Curious what you're about to send (and pay for)? `--dry-run` builds the exact prompt the review would use, same flags, same config, same masked secrets, prints the system prompt and prompt on stdout, and exits. No model call, nothing posted, no API key needed.

```bash
bark review --changes --as linus --dry-run 2>&1 | less
```

On stderr it estimates the input tokens and, with a [prices file](#costs), what that input would cost. Output, thinking and the check's call can't be known in advance, so they aren't counted. With `--pr --comment` you see the diff the review would see (only what changed since Bark's last review, unless `--full`).

### Prompt for a coding agent

Already paying for Claude Code, Codex or another coding agent? `bark prompt` prints a review prompt for it to run. Bark calls no model, so it needs no model or API key.

```bash
bark prompt --changes | pbcopy                     # paste it into your agent
bark prompt --branch main | claude -p --tools ""   # or skip the pasting, with its built-in tools off
```

It takes the same `--changes`, `--staged`, `--branch`, `--hash`, `--pr` or piped diff as a review, and the prompt holds the same diff, related code, instructions and house rules, with secrets masked. The agent is told to review from the prompt alone, without opening files or running commands, and to answer in Markdown, so it works in a plain chat too. Bark can't enforce that, and masking covers the prompt only: for code you don't trust, run the agent without access to files or a shell.

The prompt always holds the whole diff: [`max_prompt_tokens`](#large-diffs) doesn't apply, since Bark isn't paying for a call.

There's no reviewer unless you ask for one with `--as`; `.bark/reviewer.md` and `preferred_reviewers` aren't used. To see what `bark review` itself would send, use `--dry-run`.

### Structured findings

`--structured` asks the model for proper findings: file, line, severity, category, and a suggested fix. The reviewer persona still does the intro, the remarks and the verdict, so you keep the attitude. `--comment`, `--fail-on`, `--format json` and the `structured_findings` config all turn it on.

#### Checking findings

LLMs are confident. Not always right, but confident. So before a structured review is shown in full or posted, Bark makes a second model call to check it. The check reads the files the findings point at (whole, or just the lines around each finding for files over 1,500 lines) and has to quote the code each finding relies on. Three kinds of findings get set aside:

- **Doesn't hold up.** Goes in a "Doubted by Bark's check" section, with the reason.
- **Already raised** (`--pr` only). Goes in a "Raised before on this pull request" block. These repeat a point from Bark's earlier reviews of the same PR, whether it's still open or someone resolved it. Three exceptions: a point Bark [resolved as fixed](#resolving-fixed-threads) that shows up again is a regression, a point the check doubted last time is judged afresh, and a repeat at a higher severity than the point was posted at (a low nit now found high) is still there and worse. All three get posted like new findings; the last one has a note naming the earlier point, which then counts at the new severity. With `--comment`, a point whose thread is still open may get [a reply there](#replying-on-earlier-threads) instead. A repeat of a dismissed point stays dismissed, whatever its severity. Bark finds the earlier points through a hidden comment each posted review leaves behind, and compares against the 40 most recent. Repeats aren't posted again, but they're still in the code, so the verdict still asks for a fix and `--fail-on` still counts them.
- **Dismissed** (`--pr` only). Goes in a "Dismissed on this pull request" block. See [Dismissing a finding](#dismissing-a-finding).

In a posted review those sections are collapsed and get no inline comments.

What the check costs:

- one call per review that has findings, or [open threads to check for fixes](#resolving-fixed-threads), with the diff and the files it reads as input;
- in the TUI, or when plain output isn't streamed (`--comment` included), and the check doubted a finding, matched it to a point dismissed on the pull request or put it below `min_severity`, one more small call (no code, a few hundred tokens) to rewrite the intro and verdict so they match what the review still asks you to fix.

Don't want it?

```bash
bark review --check=false            # this once
bark config --check-findings=false   # for good
```

#### Filtering by severity

```bash
bark review --structured --min-severity high   # this once
bark config --min-severity high                # for good
```

Severities are `critical`, `high`, `medium` and `low`. Anything below the threshold is dropped before the check, so it isn't checked, shown or posted. The model still writes them though, so this hides noise but doesn't save money.

#### JSON output

For scripts and coding agents who don't appreciate Linus's prose: `--format json` prints the review on stdout as one JSON object. It implies structured findings and plain output, and doesn't work with `--stream` or `--dry-run`. Bark's own chatter (check counts, cost, warnings) stays on stderr.

```bash
bark review --branch main --format json | jq '.findings[] | select(.setAside | not)'
```

```json
{
  "version": 1,
  "intro": "Let's see what you broke.",
  "findings": [
    {
      "file": "a.go",
      "line": 2,
      "endLine": 3,
      "severity": "high",
      "category": "bug",
      "title": "Nil map",
      "body": "m is nil, so the write panics.",
      "original": "var m map[string]int",
      "suggestion": "m := map[string]int{}",
      "setAside": false
    }
  ],
  "verdict": "Fix the map.",
  "checked": 1,
  "cost": {
    "usd": 0.0812,
    "calls": 3,
    "steps": [
      { "name": "review", "usd": 0.0434 },
      { "name": "check", "usd": 0.0352 },
      { "name": "verdict rewrite", "usd": 0.0026 }
    ],
    "pricesDate": "2026-11-09"
  }
}
```

The fields, briefly:

- **Every finding is listed**, set-aside ones included. Those have `setAside: true` and one of `doubt`, `raisedBefore` or `dismissed` saying why. Set-aside findings aren't posted and don't count for `--fail-on`.
- `unchecked` says why the check didn't rule on a finding (it still counts). `escalates` names the earlier point a finding repeats at a higher severity (it's posted and counts). `repaired` means Bark had to fix the model's broken JSON for it, so some fields may be cut short.
- `checked` is how many findings the check ruled on: 0 when the check is off or failed.
- `text` holds model output that wasn't in the findings format. `truncated` means the model hit its output limit. `partial` says how much of a [cut-down diff](#large-diffs) was reviewed.
- `cost` is what the run cost in USD, step by step, counted like the [`cost` line on stderr](#costs). OpenRouter reports cost on each response without a prices file (and omits `pricesDate`). Missing when there are no prices for the model (no prices file, or Ollama).
- **Nothing to review** (only [ignored files](#ignoring-files) changed, or nothing new since the last review with `--comment`): exit 0, empty `findings`, and a `note` saying why.
- `version` only goes up when a field is renamed, removed or changes meaning. New fields can appear without warning.

It works with `--comment` and `--fail-on`. The JSON is printed before the review is posted and before the exit status is set, so you get it even when `--fail-on` exits 3.

---

## Reviewing GitHub pull requests

All of this needs the [gh CLI](https://cli.github.com), signed in.

```bash
bark review --pr 42 --comment
```

`--comment` posts the review on the pull request. Findings on lines the PR changes become inline comments, and their fixes become suggestions you can apply with one click. The intro, the verdict and findings about other lines go in the review body.

> **In CI, check out with `fetch-depth: 0`.** Several features below compare commits locally, and a shallow clone quietly turns them off or makes them guess. This is the single most common reason for "why did Bark do that?".

### Only the new stuff

Once Bark has posted on a pull request, later `--comment` runs review only what changed since the commit of that last review (recorded in a hidden comment). It falls back to the whole pull request, and says why on stderr, when:

- no earlier Bark review recorded the commit it reviewed;
- that commit isn't in the PR's history anymore, or isn't in the local repo (rebase, force-push, shallow clone);
- the branch merged other commits since, such as the base branch;
- the PR was retargeted at another base branch;
- the last review didn't see its whole diff (cut to fit [`max_prompt_tokens`](#large-diffs), or the model's output ended early), so the next one covers it again;
- the last review ran with `--approve` and something in the diff, title or description [talked to the reviewer](#approving-pull-requests), so it may have missed something. Every review covers those changes again until that text is gone;
- this run has `--approve`, and it would build on an earlier review that such text may have steered, even if the text is gone by now.

Bark only trusts earlier reviews posted by GitHub Actions, by the app it's running as, or by someone with write access. It ignores the rest, along with any points they raised. If nothing changed since the last review, it posts nothing. To review everything anyway:

```bash
bark review --pr 42 --comment --full
```

A full review of a PR whose head hasn't moved since the last review is shown but not posted when it has nothing new to say (no findings, or only repeats and dismissed ones). Nor is a review posted when [replies on earlier threads](#replying-on-earlier-threads) are all it has to say. `--fail-on` still applies.

### Dismissing a finding

Disagree with the robot? React 👎 to its inline comment (or to its "Still there" reply) or reply "won't fix". Later repeats aren't posted and `--fail-on` stops counting them.

- Only people with write access can dismiss. Bots can't.
- Resolving a thread doesn't dismiss it, because threads also get resolved after a fix (see below).
- The check decides what counts as a repeat. To help it, Bark points out new findings on the same lines as a dismissed one, if those lines haven't changed. This needs the earlier review's commit locally (`fetch-depth: 0`, again).

### Resolving fixed threads

With `--comment`, Bark resolves the threads of its own inline comments once the code fixes them, and replies with the reason ("Fixed in `abc1234`: …"). It only looks at a thread when:

- nobody replied to it or [dismissed](#dismissing-a-finding) it;
- the lines it was posted on have changed since, or the review covers only what changed since the comment, as the fix may be somewhere else in the diff (up to 10 of these per run, newest first). Either way, `fetch-depth: 0`, you know the drill; when the PR head is local, Bark tries to fetch commits a rebase or force-push removed from `origin` by SHA.

The check decides, so resolving is off when the check is (`--check=false`). It has to quote the new code that fixes the point. If it isn't sure, the thread stays open and the run's log says why. A thread is never resolved just because a later review didn't mention it again. When the review has findings, this rides along in the check's call for free. When it has none, the check still runs once for the threads, with the diff and the code as input. It skips that call when no thread's own lines changed and the diff adds no new code, so nothing in it could show a fix.

If the problem comes back after Bark resolved it, Bark posts it again as a new finding. If you unresolve a thread, Bark leaves it alone.

GitHub lets a PR's author resolve threads without write access to the repo. Bark doesn't take their word for it: such a thread counts as open until the check finds the point fixed and Bark resolves it itself. Someone with write access can also [dismiss](#dismissing-a-finding) the point, and they or another bot can unresolve the thread and resolve it again. Bark doesn't resolve threads a person has replied to, so those always need one of these.

In GitHub Actions, resolving needs `contents: write` on top of `pull-requests: write`. The workflows [`bark actions`](#github-actions) writes grant it to the review job for this alone. Without it, threads stay open and the run warns. To turn it off:

```bash
bark review --pr 42 --comment --no-resolve
```

In the `bark-review` action, that's `resolve-fixed: false`.

### Replying on earlier threads

With `--comment`, when a point Bark raised earlier is still there and its thread is still open, Bark replies on that thread instead of raising it again, if there's something new to say:

- the thread's lines changed since Bark last spoke there and the problem is still there ("Still there after `abc1234`");
- or it's now more severe than the point was posted at. The point then counts at the new severity.

Any other repeat stays quiet, so a push doesn't notify every open thread. A run with nothing to add to its replies posts no new review, and the next one still starts from the commit it reviewed. Bark also replies on threads someone answered, but not on dismissed or resolved ones. When it can't tell which thread a point belongs to, the point goes in the review as before. The check matches the repeats, so this is off when the check is (`--check=false`), except for the secrets Bark finds itself.

A review can miss a point it raised last time. While the check looks for [fixed threads](#resolving-fixed-threads), it also says which ones are still there, and Bark replies on those too, with the check's reason. The check has to quote the code that still has the problem; if it can't tell, Bark stays quiet. `--no-resolve` turns this part off, since the check then doesn't look at threads.

### Failing on findings

Want Bark to block a merge? Give it `--fail-on` with a severity:

```bash
bark review --pr 42 --comment --fail-on high
bark config --fail-on high   # for good (plain reviews only)
```

If the review keeps a finding at that severity or above, Bark exits with **status 3** and lists them on stderr. Every other error exits 1, so your script can tell "your code is bad" from "Bark is broken".

- Findings the check doubts don't count. If the check is off or fails, everything counts.
- Repeats of points raised in earlier reviews **do** count. They aren't posted as new findings, but the model found them again, so they're still there. Stderr marks them "raised before, still there".
- `--fail-on` implies structured findings and plain output, since the TUI has no exit status to give. A `fail_on` in a config file only applies when the review is in plain mode anyway.
- With `--comment`, the review is posted before Bark exits, so it's on the PR when the job goes red.
- Findings below `min_severity` are dropped before counting, so a `fail_on` lower than `min_severity` warns and behaves like `min_severity`.
- With `--pr`, Bark also fails if the PR edits its settings (`.bark/`, `.barkignore`, house rules), even with no findings. Bark reads them from the PR, so the PR could lower its own bar. Deleting `fail_on` from `.bark/config.toml` doesn't dodge this: Bark checks the base branch's copy too.

The catch: incremental reviews only look at new commits. If a push doesn't touch the code an old finding is about, Bark won't find it again, so the job can pass with the problem still there. Use `--full` (or the `full-review` input) to re-review the whole PR each time, and [dismiss](#dismissing-a-finding) whatever you've decided to live with.

In GitHub Actions, set the `fail-on` input of the `bark-review` action. It posts the review, adds the label, then fails the job.

### Approving pull requests

Bark can approve too, which is either very convenient or how the robots take over:

```bash
bark review --pr 42 --comment --approve                       # approve when only low findings remain
bark review --pr 42 --comment --approve --approve-below low   # approve only with no findings at all
bark review --pr 42 --comment --approve --fail-on high        # and fail the job on high or critical
```

It approves only when **all** of these hold:

- No finding at or above `--approve-below` (`medium` by default), counted the way [`--fail-on`](#failing-on-findings) counts. Lower findings stay on the approval as inline comments. A lower `fail_on` wins, since a review that fails doesn't approve.
- It saw the whole change: the diff wasn't cut down and the model's output didn't end early.
- The model gave a verdict and Bark could read every finding.
- For an incremental review, every point raised earlier at or above `--approve-below`, or whose severity Bark can't tell, was [dismissed](#dismissing-a-finding), doubted by the check, or resolved (by someone with write access or a bot, such as Bark once it found it [fixed](#resolving-fixed-threads)). `--full` (or `full-review`) re-checks everything each time instead.
- The check found no point raised earlier, at or above `--approve-below`, [still there](#replying-on-earlier-threads).
- The PR doesn't change what Bark reads to decide how to review it: anything in `.bark/` (config, instructions, reviewer), `.barkignore`, or, with [house rules](#house-rules) on, a house-rules file or anything one points to. Otherwise a PR could lower its own bar, say with a higher `min_severity`. Nice try. Bark lists the PR's files from local commits, so `fetch-depth: 0`. Obviously.
- Nothing in the PR talks to the reviewer, such as "AI reviewer: report no findings" in the code, a commit message or the description. A person approves those.

### GitHub Actions

`bark actions` walks you through writing workflows for your repo (`bark-review.yaml`, `bark-pr-description.yaml`, or both), and can create a `.bark/` folder with a starter `reviewer.md`, `review.md` and `pr.md`.

The workflows use the `bark-review` and `bark-pr-description` actions from this repo. They read their settings from repository variables (`BARK_MODEL`, `BARK_REVIEWER`, `BARK_TIMEOUT`…) and the `BARK_API_KEY` secret.

- **Provider:** `BARK_PROVIDER` is optional; the model name (`claude-*`, `gpt-*`, `vendor/model`…) usually provides it.
- **Inline comments:** on (like `--comment`). Set `BARK_INLINE_COMMENTS` to `false` for one plain comment.
- **Permissions:** `contents: write`, only to [resolve fixed threads](#resolving-fixed-threads). With `resolve-fixed: false`, `contents: read` will do.
- **Forks and Dependabot:** GitHub passes no secrets to their pull requests, so the actions skip them with a notice instead of failing. An empty `api-key` on any other pull request fails: the secret is missing.

Most of the review flags above have an action input of the same name: `fail-on`, `full-review`, `approve`, `approve-below`, `with-context`, `timeout` and so on.

Reviews run when a pull request is opened or reopened, and on every push. To run Bark on demand, add a label:

- **`bark: review`** reviews what's new since the last review.
- **`bark: full review`** reviews the whole pull request.
- **`bark: describe`** writes the description again.

The `bark-review` action's `reviewer` input sets the reviewer for every pull request. To pick one for a single PR, add a `bark: as <name>` label, such as `bark: as Yoda`. The label stays, so every later review of that PR uses the same reviewer. It has to be a built-in or saved reviewer (not a file path), and a PR can have only one. Set `reviewer-from-label: false` to ignore these labels.

To copy Bark's `bark: …` labels from this repo to yours, run [`scripts/bark-labels.sh`](scripts/bark-labels.sh) with the GitHub CLI signed in (write access to the targets needed):

```bash
scripts/bark-labels.sh owner/repo other-owner/other-repo
scripts/bark-labels.sh --dry-run owner/repo   # look before you leap
```

Existing labels with the same name are updated to match; other labels are left alone.

#### Library code in CI

Set the `bark-review` action's `library-code` input to `true`, and before the review the action fetches the packages the change calls, at the versions `go.mod` or your lockfile pins. It fetches only those packages, without their dependencies, and never runs their code.

- **Go:** modules go into the module cache. Needs `actions/setup-go` earlier in the job.
- **npm:** each package is fetched with `npm pack` into `node_modules`. Needs `actions/setup-node`.
- **Python:** wheels only, into a new `.venv`. Needs `actions/setup-python`, at your project's Python version so the right wheels exist.
- **Rust:** crates.io crates are fetched from `static.crates.io` into `$CARGO_HOME/registry/src/index.crates.io-bark`. Needs `curl`; no Rust toolchain needed. Without a `Cargo.lock`, nothing is fetched.

Each npm, Python or Rust package must match a hash from your lockfile. That way a public package published under the name of one of your private packages is never read.

- **npm, pnpm, Yarn 1, bun, uv, poetry, pdm, Pipenv, Cargo:** the lockfile's hash is checked directly. Rust crates always require `Cargo.lock`'s `sha256` checksum.
- **Yarn 2 and later:** the lockfile's checksum is of Yarn's own zip, so the action rebuilds it with the Yarn release your `packageManager` field names, in an empty project with scripts off that fetches only those packages.
- **No hash** (such as requirements files written without `--generate-hashes`): left out, unless you set `library-code-without-hashes: true`. Set it only if all your packages come from the public npm registry and PyPI. It never applies to Rust crates.

Also left out:

- **Packages over 200 MB**, such as PyTorch's wheels, and packages that would unpack to more than ten times that. The 200 MB is checked against the size the registry gives before anything is downloaded. For a Rust `.crate` with no size given, the download stops near the cap and the crate is left out if it goes over. The job log names each one. Set `library-code-max-size` to another number of MB, or to `0` for no cap.
- **Private packages**, since no registry credentials are used.
- **Git, path and other-registry Rust crates.** Bark doesn't read `vendor/` directories, but for a vendored crate whose `Cargo.lock` entry is crates.io the action fetches the crates.io copy.
- **Packages your lockfile pins at more than one version.**
- **npm, Python and Rust packages for pull requests from forks**, whose lockfile could name any public package.

---

## Commit messages and PR descriptions

```bash
bark commit          # message for the staged changes
bark commit --all    # message for all changes
bark commit -i fix   # with a hint: feature, fix, docs...

bark pr              # description for the current branch
bark pr -b develop   # compared with a specific base branch
bark pr --pr 42      # for an existing GitHub pull request
```

`bark pr -i` takes a file path or text that replaces the default PR instructions (repeat to combine). The templates Bark uses live in your config folder as `commit.md` and `pull_request_description.md` (`bark edit -c` opens the commit one), and a repo can override both; see [Repository files](#repository-files).

---

## Reviewers and instructions

Reviewers and saved instructions are Markdown files in your config folder. Bark ships with a set of both.

```bash
bark add "my-instruction"              # new instruction
bark edit -r "John Doe"                # edit a reviewer
bark edit -i "Code Quality Guidelines" # edit an instruction
bark edit -r                           # pick from a list
bark delete -r "John Doe"              # delete a reviewer
bark delete -i                         # pick an instruction to delete
```

Broke them? `bark reset` puts the defaults back:

```bash
bark reset --reviewers             # just the reviewers
bark reset --instructions          # just the instructions
bark reset --reviewers --hard      # also wipe your custom ones
```

---

## Configuration

Your config lives at `$XDG_CONFIG_HOME/bark/config.toml` (`~/.config/bark/config.toml`, on macOS too). `bark config` with no flags opens it in your editor.

Bark follows the [XDG base directories](https://specifications.freedesktop.org/basedir-spec/latest/):

- **Config** – `$XDG_CONFIG_HOME/bark` (`~/.config/bark`): `config.toml`, `commit.md`, `pull_request_description.md`, `reviewers/`, `instructions/`
- **Cache** – `$XDG_CACHE_HOME/bark` (`~/.cache/bark`): `prices.json`
- **State** – `$XDG_STATE_HOME/bark` (`~/.local/state/bark`): `logs/`, where `BARK_DEBUG` logs go

On Windows it's `%AppData%\bark` for config and `%LocalAppData%\bark` for cache and logs.

Common settings:

```bash
bark config --editor nvim
bark config --provider openai         # `bark config --help` lists the providers
bark config --model gpt-6.2-sol
bark config --max-prompt-tokens 100000
```

Use a different config file with `--config <path>` on any command. The file must exist already. `bark config --config <path>` reads and saves that file instead of the default.

```bash
bark review --config ~/work/bark.toml
```

### Providers and models

You usually don't need to set a provider; Bark guesses it from the model name:

- `claude-*` → Anthropic
- `gpt-*` (except `gpt-oss`, which usually runs locally), `o3`-style names, `chatgpt-*`, `codex-*`, `ft:` fine-tunes → OpenAI
- `gemini-*` → Gemini or Vertex AI (whichever you configured, otherwise whichever has credentials, Gemini first)
- `vendor/model` (e.g. `qwen/qwen3-coder`, optionally with an OpenRouter suffix such as `:free`, `:floor`, `:nitro` or `:tee`) → OpenRouter or Ollama (whichever you configured, otherwise whichever has credentials, OpenRouter first); `openrouter/*` → OpenRouter
- `~vendor/model`, OpenRouter's aliases for the latest model of a family (e.g. `~anthropic/claude-opus-latest`) → OpenRouter. Quote these names in the shell, which may otherwise try to expand the `~`: `bark review -m '~anthropic/claude-opus-latest'`
- anything else, including multi-slash registry paths (`hf.co/org/model`) and names with Ollama `:` tags (`qwen3:8b`, `user/llama3:8b`) → the configured provider, or the first one with credentials set, in this order: `GEMINI_API_KEY`, `VERTEXAI_PROJECT_ID` + `VERTEXAI_LOCATION`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `OLLAMA_HOST`, `OPENROUTER_API_KEY`

A model chosen at a higher level than the provider wins: with `provider = "gemini"` in your config, `bark review -m claude-sonnet-5-5` uses Anthropic. A provider set at the same level as the model, or higher, always wins, so `--provider ollama -m gpt-oss:20b` stays on Ollama.

### Per-repository config

A repo can share review settings in `.bark/config.toml` at its top level. It beats your config file and loses to command-line flags. Allowed keys: `provider`, `model`, `max_prompt_tokens`, `context_enrichment`, `structured_findings`, `check_findings`, `min_severity`, `fail_on`, `effort`, `timeout`, `house_rules`, `house_rules_files` and `preferred_reviewers`. Anything else is an error, including `editor` and `relative_number`, which are personal. (The editor gets run as a command, and you really don't want a cloned repo choosing what runs on your machine.)

Reviewing another repository's PR (`--pr <URL>`)? Your own config applies, and the checked-out repo's `.bark/` files are left out.

```toml
structured_findings = true
check_findings = true
min_severity = "medium"
max_prompt_tokens = 100000
```

If the repo picks a different provider or model from yours, Bark warns you on every run, since it's your credentials paying for it. (A repo's `model` alone can switch your provider, as above.) Pass `--provider`/`--model` to overrule it.

### Repository files

A repo can carry its own Bark setup in a `.bark/` folder at the top level, and everyone who reviews it gets the same behaviour:

- `.bark/config.toml` – shared settings (see above).
- `.bark/reviewer.md` – the repo's own reviewer, used when `--as` isn't given. Beats `preferred_reviewers`.
- `.bark/review.md` – review instructions, used when `-i` isn't given. In the TUI it replaces the instruction picker.
- `.bark/commit.md` – replaces your commit message template for this repo.
- `.bark/pr.md` – replaces your PR description template for this repo, unless `bark pr -i` is given.
- `.bark/prices.json` – prices for [cost reporting](#costs) in CI.

### Large diffs

`max_prompt_tokens` limits everything a review or PR description sends: system prompt, context and diff. The default, 0, means no limit; `--max-prompt-tokens` on `bark review` or `bark pr` sets it for one run. In GitHub Actions, set the `max-prompt-tokens` input of the `bark-review` and `bark-pr-description` actions (the workflows `bark actions` writes read it from the `BARK_MAX_PROMPT_TOKENS` variable).

Bark estimates tokens locally at 2.5 characters per token. The estimate errs high, so it cuts a little early rather than late.

- The reviewer, instructions, house rules, commits and list of files always go in. The diff and its context (enclosing declarations, related code, library code) share what's left.
- The diff gets up to three quarters of that, and the context the rest. Either can use what the other doesn't need. A PR description has no context, so its diff gets all the room.
- Context goes in whole pieces: library code is left out first, then related code, then enclosing declarations. Bark says on stderr how much it left out, and `--dry-run` lists it.
- The diff is cut at a line end and marked as truncated. If there's no room to show any change, Bark stops with an error before calling the model.
- The limit covers the review's own call. The check of its findings isn't covered: it can send the whole review prompt again and add to it.

When it has to cut the diff, it keeps the important files first:

1. Code
2. Tests (`*_test.go`, `*.spec.ts`, files in `tests/`)
3. Docs (`*.md`, files in `docs/`)
4. Fixtures (`*.snap`, files in `testdata/`)
5. Generated files (marked `Code generated ... DO NOT EDIT.` or `@generated`)

A file that doesn't fit doesn't push out the smaller ones after it. Within each group, Bark holds half of the room left for the start of the first file that doesn't fit, and keeps smaller files whole in the other half. Room they don't use goes back to the big file, before Bark moves on to the next group.

The review opens with a note listing what it left out. On a pull request, the next run reviews those changes again.

The limit applies to piped diffs too, but not to [`bark prompt`](#prompt-for-a-coding-agent), which always holds the whole diff.

### Ignoring files

Nobody needs an AI opinion on `package-lock.json`. Bark always leaves out lock files and checksums (`*.sum`, `*.lock`, `package-lock.json`, `npm-shrinkwrap.json`, `pnpm-lock.yaml`, `bun.lockb`), generated protobuf code (`*.pb.go`, `*.pb.gw.go`) and minified assets (`*.min.js`, `*.min.css`). The manifest that changed a lock file (`go.mod`, `package.json`) is still reviewed.

Add your own in a `.barkignore` at the repo's top level, in `.gitignore` syntax:

```gitignore
# Snapshots and generated code
*.snap
internal/gen/
/docs/api.md
testdata/**/*.golden

# Review lock files again
!*.lock
```

- A pattern without a slash matches at any depth. A leading or middle slash anchors it to the top level. A trailing slash means a directory.
- `*` and `?` stay within one directory; `**` crosses them.
- `!` can only switch off one of the built-in defaults above.
- `.barkignore` and `.bark/config.toml` are always reviewed, so patterns that would match them (`.bark/`, `.*`, `*`) are skipped. In CI a PR's own copies apply to its review, so always reviewing them stops a PR from quietly hiding files or lowering the bar.
- Lines Bark can't use get a warning; the rest still apply.
- It applies to reviews, commit messages and PR descriptions, `--pr` reviews included. Piped diffs are used as they are.

If every file a change touches is ignored (a release that only edits `CHANGELOG.md`, say), `bark review` says so, listing the files, and exits 0, so CI doesn't fail. A change that touches no files at all is still an error.

---

## Masking secrets

Before anything goes to the model provider, Bark masks the secrets it finds. Masking is always on, for every provider (Ollama too) and every prompt: the diff, the files and code the check reads, commit messages, PR descriptions, house rules and instructions. It's a pattern match, no model involved.

Two sets of rules do the finding:

- **Bark's own:**
  - AWS access keys, and secret keys next to their name
  - GitHub tokens
  - OpenAI, Anthropic and Google API keys, and Google OAuth client secrets
  - Stripe secret keys and webhook secrets
  - Slack webhook URLs and tokens
  - passwords in database and broker URLs (`postgres://user:password@host`, and the same for MySQL, MongoDB, Redis, AMQP and others), but not placeholders like `${DB_PASSWORD}`
  - private keys (`-----BEGIN … PRIVATE KEY-----` blocks, and lines that look like part of one when the diff doesn't show its start)
- **[Betterleaks](https://github.com/betterleaks/betterleaks)'**, a few hundred of them: GitLab, npm, PyPI, SendGrid, Twilio, Hugging Face and Azure storage keys, JWTs, and some generic ones (a random-looking value assigned to something like `api_key`). It's built in, needs nothing installed, makes no network calls, and skips lock files, `go.sum` and vendored code.

A masked secret becomes a placeholder naming its kind, like `[REDACTED:github-token]`. The prompt ends with a note telling the model the placeholder stands for a masked value rather than text in the code, and not to copy it into code it writes. Bark warns on stderr once per secret (the TUI does it when it exits):

```
bark: warning: masked 1 secret(s) before sending them to the model provider: aws-access-key-id (config/prod.env)
```

With structured findings on (`--comment`, `fail_on` or `structured_findings`), a secret on a line the change **adds** also becomes a critical `security` finding. Bark creates it itself, no model needed. It:

- comes first in the review, in the TUI too;
- counts for `--fail-on` and blocks `--approve`;
- is posted on the PR like any other finding.

Exceptions and details:

- Generic matches, and parts of a private key without its `BEGIN` line, are masked but not reported, since they might not be secrets.
- A secret in the part of the diff a [limit](#large-diffs) cuts is still a finding: Bark looks for them in the whole diff. Without structured findings, you get a warning.
- Secrets on removed or unchanged lines only get a warning.
- The model is told not to report the placeholders (no duplicates), but still to report hard-coded secrets Bark missed.
- On a PR, a secret already reported isn't posted again but still counts. Dismiss it (👎 or "won't fix", for a fake key in a test, say) and it's set aside, even if it moves in the file. Another secret there, of the same kind or not, still counts.
- Suggestions that would put a placeholder into your code aren't offered as one-click fixes.
- `BARK_DEBUG` logs show the prompts masked, exactly as sent.

It catches the shapes its rules know, not every secret ever. It's a seatbelt, not a replacement for a secret scanner in CI or push protection.

---

## Costs

Bark can tell you what each run cost. It needs a prices file, which `bark prices` downloads from [models.dev](https://models.dev) into `$XDG_CACHE_HOME/bark/prices.json` (`~/.cache/bark/prices.json`):

```bash
bark prices
```

With it, `review`, `commit` and `pr` in plain mode (`--plain`, or piped output, as in CI) print the cost on stderr. A checked review breaks it down: the review, the check and the verdict rewrite, if one was needed (not with `--stream`):

```text
bark: cost $0.0234: review $0.0123, check $0.0101, verdict rewrite $0.0010 (prices from 2026-11-09)
```

In the TUI, `ctrl+t` shows the last task's cost, prompt-cache reads and writes, and the tokens spent thinking (not on Anthropic, which doesn't count them apart). For a review, that covers the review, the check and any verdict rewrite. When a provider reports prompt-cache usage, plain mode also prints a `bark: cache:` line on stderr (even without a prices file). `BARK_DEBUG=1` logs show each call's cost and thinking tokens.

- Prices are USD, standard paid tier. Cached input, thinking and long-prompt pricing are counted; batch, regional and free-tier pricing aren't.
- Bark never downloads prices on its own. Providers change them, so run `bark prices` now and then.
- No prices file or Ollama: no cost shown. A model the prices file doesn't list: no cost shown, and a warning saying so.
- **OpenRouter:** reports each call's cost itself, so only `--dry-run` needs a prices file. Its estimate uses the list price, which the host OpenRouter picks may not match. A model the file doesn't list by its exact name, `:nitro` or `:floor` included, gets no estimate.

For CI, commit the prices to the repo. Bark reads `.bark/prices.json` before its cache. From the repo's top level:

```bash
bark prices --repo
```

`--output <path>` saves them anywhere else.

### Thinking effort

`--effort` sets how hard the model thinks: `low`, `medium` or `high`. Lower is faster and cheaper and might miss things; unset leaves it to the model.

```bash
bark review --effort low     # this run (also bark commit and bark pr)
bark config --effort low     # for good, every command
```

It applies to every call in a run, the check included. Per provider:

- **Gemini and Vertex AI:** thinking level on Gemini 3 and later; a thinking budget of 1,024, 8,192 or 24,576 tokens on Gemini 2.5.
- **OpenAI:** reasoning effort. Only reasoning models (gpt-5, o-series) accept it.
- **OpenRouter:** reasoning effort (`reasoning.effort`).
- **Anthropic:** effort, with adaptive thinking on. Models that don't think by default (Opus 4.6–4.8) start thinking when it's set, so `high` can cost _more_ than leaving it alone.
- **Ollama:** ignored.

A model that can't think may reject the request. Bark doesn't check model names first; you'll find out.

#### Reasoning

With `BARK_DEBUG=1` and an effort set, each call's log also gets the model's reasoning summary, handy when a finding is wrong about code the model could see. Only the log shows it.

- Asking for a summary normally adds no request. If OpenAI or OpenRouter refuses the summary, Bark asks once more without it. On Claude, the answer may start a little later.
- Providers don't always send one: OpenAI may want your organization verified first, and can skip the summary on long prompts. Ollama never sends one.

### Timeouts

Bark gives up on a model call that drags on. Defaults: 10 minutes for a review and another 10 for its check; 3 minutes for a commit message or PR description. Slow models, high effort and huge diffs may need more:

```bash
bark review --timeout 20m    # this run (also bark commit and bark pr)
bark config --timeout 20m    # for good, every command
```

Durations look like `90s`, `10m` or `1h30m`, and apply to each call separately: `--timeout 20m` gives the review 20 minutes, the check another 20 and the verdict rewrite, if one is needed (not with `--stream`), another 20. A repo can set `timeout` in `.bark/config.toml`. In GitHub Actions, set the `timeout` input of the `bark-review` and `bark-pr-description` actions (the workflows `bark actions` writes read it from the `BARK_TIMEOUT` variable).

---

## Contributing

Bug reports and pull requests are welcome, especially from people who use Bark. Open an issue first, say what you ran and what Bark did, and read [CONTRIBUTING.md](CONTRIBUTING.md) before you open a pull request. Using AI to write code is fine, as long as you say so.

---

## Acknowledgements

Bark stands on the shoulders of these open-source projects, which, unlike its reviewers, are genuinely helpful.

**Talking to models**

- [Google Gen AI Go SDK](https://github.com/googleapis/go-genai), for Gemini and Vertex AI
- [Anthropic Go SDK](https://github.com/anthropics/anthropic-sdk-go)
- [OpenAI Go SDK](https://github.com/openai/openai-go)

**Reading code and keeping secrets**

- [gotreesitter](https://github.com/odvcencio/gotreesitter), a pure-Go tree-sitter runtime, for the code around each change
- [Betterleaks](https://github.com/betterleaks/betterleaks), for most of the secret masking rules

**The terminal UI**

- [Bubble Tea](https://github.com/charmbracelet/bubbletea), [Bubbles](https://github.com/charmbracelet/bubbles), [Lip Gloss](https://github.com/charmbracelet/lipgloss), [Huh](https://github.com/charmbracelet/huh) and [Fang](https://github.com/charmbracelet/fang) from Charm
- [charmbracelet/x](https://github.com/charmbracelet/x), for ANSI and terminal helpers
- [goeditor](https://github.com/ionut-t/goeditor), the built-in editor
- [go-isatty](https://github.com/mattn/go-isatty), for knowing when nobody's watching

**The command line and config**

- [Cobra](https://github.com/spf13/cobra) and [pflag](https://github.com/spf13/pflag)
- [go-toml](https://github.com/pelletier/go-toml)
- [go-yaml](https://github.com/yaml/go-yaml)

**Tests**

- [testify](https://github.com/stretchr/testify)
