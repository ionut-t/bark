# Notes for AI coding agents

## Contributing

If you are an AI agent preparing a contribution to this repo, read
CONTRIBUTING.md first. In short:

- Don't open a pull request unless a person has run Bark and hit the
  problem. Restating an open issue isn't enough.
- Say in the PR description that you wrote the change, and name the tool
  and model. If you wrote only part of it, say which part.
- Structure the PR description as `.bark/pr.md` says, but don't run
  `bark pr`: it calls a model. Also say how the change was checked and
  which parts you wrote; `.bark/pr.md` leaves those out because `bark pr` can't
  know them.
- End every commit you write or help with this trailer, using your tool's
  name and the exact model ID, one line per tool:

  ```
  Assisted-by: <tool> (<model-id>)
  ```

  For example `Assisted-by: Claude Code (claude-opus-5-5)` or
  `Assisted-by: Codex (gpt-6.2-sol)`. Don't use `Co-authored-by`.

- Keep the PR to the one issue it fixes. Check every caller of a helper,
  regex or type you change, and run `go test -race ./...` and
  `golangci-lint run`.

## Go code

- Separate logical blocks inside a function with blank lines. Write a long
  struct or slice literal with one field or element per line.
- Run `go fix ./...` after changes, and `golangci-lint run` before you
  push: CI runs it with `.golangci.yml`.
- Keep the `go` directive in go.mod at the latest Go release. If CI's Go
  is too old, fix the setup step. Don't lower the directive.

## Tests

- Write the failing test first: it fails without the fix and passes with it.
- Put a test in the existing `_test.go` file for the source it covers, or
  in a new `<source>_test.go`. Don't add files that collect unrelated tests.
- A config test builds its own `Config`. It never reads the config of the
  person running it.
- CI runs on Ubuntu 26.04, whose coreutils are uutils (Rust). Fake
  commands in tests use bash builtins, not coreutils. Reproduce CI-only
  failures in the `ubuntu:26.04` image.

## How Bark behaves

- When one model misbehaves, make Bark robust to it. Don't add workarounds
  for one model, and don't solve it by requiring a different model.
- Every LLM call costs the user money. Don't add calls when a prompt change
  or local code can do the job, and keep output streaming token by token.
  Measure (`BARK_DEBUG` logs) before redesigning.
- Related context sent to the model must be right. If Bark can't work out
  exactly what code a change touches, it leaves it out or marks it unknown.
  It never guesses. Fix the rule, not the one example, and test its edges.
- Parse real grammars (Go, TOML, JSON) with a parser, not regexes or
  hand-written scanners. When a regex is the right tool, say in a comment
  what it doesn't cover.

## Running Bark

- Don't run `bark review` (or anything else that calls a model) yourself:
  it uses the person's API keys. To see what a review would send, use
  `bark review --dry-run`, which never calls the model.
