# Agent instructions

- Follow the architecture, Go conventions, and verification requirements in [CONTRIBUTING.md](CONTRIBUTING.md).
- Treat the committed docs as the behavior contract and keep them truthful:
  - [docs/architecture.md](docs/architecture.md) — layers, ports, the division of labor (deterministic Collie vs coordinator judgment), the testing discipline.
  - [docs/glossary.md](docs/glossary.md) — the vocabulary; new user-facing concepts must be defined there before they appear in the CLI, API, config, or events.
  - [docs/configuration.md](docs/configuration.md) — every config and workflow field; document schema changes here.
  - [docs/cli.md](docs/cli.md) and [docs/http-api.md](docs/http-api.md) — every command, flag, and endpoint; document CLI/API changes here.
- The project owner is learning Go. Explain relevant Go concepts before implementation and review important code afterward.
- Work on one agreed task at a time. Implement, test, explain, and stop for review before starting the next task.
- Keep each change limited to the current task. Do not add speculative features or unrelated refactors.
- Do not create Git commits unless the user explicitly asks.
- Doc changes accompany the code they describe: a behavior change without its doc update is an incomplete change.
