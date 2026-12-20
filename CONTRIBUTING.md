# Contributing

Bug reports, ideas and pull requests are welcome. Most useful are
contributions from people who use Bark: on their own code, in CI or on
pull requests.

## Issues

Open an issue for a bug or an idea before you write code for it. Say what
you ran, what Bark did and what you expected. For a review that went wrong,
`--dry-run` prints the prompt Bark would send. Paste the part that matters,
with anything private taken out.

## Pull requests

- **Show that you used it.** Say how you came across the problem and how
  you checked the fix in a real run of Bark, not only in the tests. A PR
  that only restates an issue gets closed, and so does one from a batch
  of PRs opened across many repos.
- **Ask first on someone else's issue.** Comment on the issue before you
  start, so two people don't fix the same thing. If I've said I'm on it,
  please leave it to me.
- **Keep it to one change.** Fix one bug, or a few related bugs in one
  area. Unrelated cleanups belong in a separate PR.
- **Start with a failing test.** It should fail without your fix and pass
  with it. Put tests in the existing `_test.go` file for the source you
  change, or in a new `<source>_test.go`.
- **Check what else uses the code you change.** Shared helpers, regexes
  and types often have more than one caller. Run the tests of every
  package that uses them.
- **Run the checks CI runs:**

  ```sh
  go fix ./...
  go test -race ./...
  golangci-lint run
  ```

- **Say if AI wrote any of it.** If an AI tool wrote part of the code,
  the tests or the PR description, name the tool and model in the PR
  description and say which parts it wrote. Also end each commit it
  helped with an `Assisted-by: <tool> (<model-id>)` trailer, one line per
  tool, such as `Assisted-by: Claude Code (claude-opus-5-5)`. Don't use
  `Co-authored-by` for an AI tool. AI help is fine. Not saying so isn't.
- **Use a Conventional Commits title,** such as `fix(git): …` or
  `feat(review): …`, and link the issue with `Fixes #N`.

I may close a PR that doesn't follow these points. Closing it says nothing
about the problem it reported.
