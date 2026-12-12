# code-intel (working name)

Runs the tests a change touches before you push, and every test when it cannot tell.

`code-intel` is a small Go binary. It does not parse code and keeps no index. It reads a short
profile committed in your repository, works out which files changed, and hands the selection to the
tools your stack already has: workspace manifests for JavaScript and TypeScript, `go list` for Go,
`vitest related`, `jest --findRelatedTests`, `pytest-testmon`, or plain path rules.

Status: in development. Nothing is released yet.

## The one rule

It never narrows a test run on a weak answer. A file no rule covers, a selector that is missing or
fails, or a change to a lockfile, config or CI file means the full suite, with the reason printed.

## What it does not claim

- It is a selector with a safety rule, not a guarantee. Keep the full test run in CI on every pull
  request.
- Time saved and defects prevented are unmeasured.

## Trust model

The binary runs only the commands written in the repository's committed profile, prints each one
before running it, and downloads nothing. Treat a profile the way you treat that repository's test
script.

## License

Apache-2.0. See [LICENSE](LICENSE).
