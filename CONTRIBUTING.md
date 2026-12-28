# Contributing

Ideas, bug reports and pull requests are welcome.

## Report a bug

Open an [issue](https://github.com/gstamatakis95/argus-knowledge-base/issues) with the version (`argus version`), what you did, what you expected and what happened. A short made-up text that shows the problem helps most. Never paste real customer data. A security hole goes [here](SECURITY.md) instead, not into an issue.

## Change something

1. For anything bigger than a fix, open an issue first, so that nobody works for nothing.
2. Start with the quick loop. It needs Go and nothing else:

   ```bash
   ARGUS_DATABASE_URL=memory:// go run ./cmd/argus demo   # the program with sample data, http://localhost:8080
   make bench                                             # does it still find the right facts? A few seconds
   ```

3. Read [AGENTS.md](AGENTS.md). It holds for people too: where things are, the rules of the code, and which rules a tool checks for you.
4. Add a test that fails without your change. Tests never call a model, so you need no API key.
5. When behaviour changes, change its guide in `docs/pages/` in the same pull request.
6. Run `make check` before you push, and say in the pull request that it passed. `make full` also runs Postgres and the browser suites. If you cannot run it, say so, and it will be run for you before the merge.

## Licence

Argus is under the [Apache License 2.0](LICENSE), and what you contribute comes under it too (section 5 of the licence). Contribute only what you wrote or may pass on. If you bring in somebody else's code, font or data, put its licence next to it and add that file to `ownParts` in `tools/release/licences.go`, so that it is in every release.
