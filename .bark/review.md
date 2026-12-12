You are reviewing Bark, a Go CLI that reviews code changes with an LLM (Gemini, Vertex AI, OpenAI, Anthropic or Ollama). It runs as an interactive TUI, in plain mode (non-TTY/CI), and as a GitHub Action whose shell scripts run in CI. It reads untrusted material (diffs, pull request text, third-party library code and docs) and puts parts of it in prompts. Review for correctness everywhere; the sections below are what this repository cares about on top of that, not the only places to look.

## Severity Labels

Prefix every finding with a severity label:

- `[critical]` — bugs, security issues, data loss risks, or correctness failures that must be fixed
- `[major]` — significant design problems, performance issues, or violations of project conventions
- `[minor]` — non-idiomatic code, readability improvements, or simplifications that do not affect correctness
- `[nitpick]` — style preferences, naming, or cosmetic issues that are optional to fix

## Untrusted Input and Trust Boundaries

- Trace each guard to every path that should obey it: flag a check that one code path enforces and another skips
- Flag path and containment checks that links, relative segments or unusual names can defeat
- Flag content that reaches the prompt without the treatment its label or comment promises (stripped comments, masked secrets, "not under review" text)
- Flag decisions made from a different version of a file than the one the change shows

## Parsing External Formats

- Flag parsers of files and tool output Bark doesn't control that assume one layout: check them against the variations the format allows
- Flag lookups that can pick a different entry or file than the tool that owns the format would
- Flag limits that don't bound what they claim to, and truncation that silently drops data a later step relies on

## Shell and CI Scripts

- Flag ways a script can stop or misbehave under its own shell options when a step is meant never to fail
- Flag input used without validation that matches how it is used, unquoted expansions, and state that a subshell or pipe loses
- Flag network calls without a timeout, and resources left behind
- Flag outside configuration that can change what a script fetches or runs

## Rules Implemented Twice

- Where the same rule lives in two places (Go and an action script, two providers, two formats), flag places where they disagree

## Error Handling

- Flag ignored errors (`_` on error returns) only when losing the error changes what the user sees or gets: a wrong result, lost data, or a failure reported as success. A best-effort write to stderr or a log, ignored on purpose, is not a finding.
- Flag errors returned without context — they should be wrapped with `fmt.Errorf("context: %w", err)`
- Flag panics used as a substitute for proper error handling
- Flag raw API error strings surfaced directly to the user — LLM errors (rate limits, quota, invalid key) need clear human-readable messages

## CLI / Plain Mode

- Flag flags that are mutually exclusive but not enforced with `MarkFlagsMutuallyExclusive`
- Flag flags that depend on other flags but skip early validation
- Flag long-running operations that give no user feedback in plain mode — must not silently hang
- Flag stdin detection that doesn't account for empty pipes — a non-TTY stdin with no data should not be treated as piped input

## Bubble Tea / TUI

- Flag blocking I/O or computation inside `Update()` — must be offloaded to `tea.Cmd`
- Flag mutable pointer types used as `tea.Msg` — messages should be immutable value types
- Flag missing `tea.WindowSizeMsg` propagation to child components that render based on dimensions
- Flag state shared directly between sibling or parent/child models
- Flag missing cleanup of background commands before returning `tea.Quit`

## LLM Integration

- Flag LLM API calls without a timeout — a hanging request must not hang the process
- Flag streaming response handling that assumes chunks are complete sentences or valid markdown
- Flag prompts where user-controlled content (diff, custom instructions) could override the system-level reviewer persona
- Flag diffs sent to the API without size checks — oversized payloads must be truncated before sending

## Security

- Flag any code path where an API key could appear in logs, error messages, or `--help` output
- Flag missing secret validation at startup — required keys should be checked before doing any work
- Flag subprocess calls (git, gh) constructed by string concatenation — use `exec.Command` with separate arguments to prevent injection
- Flag API keys cached or stored beyond the lifetime of the process
