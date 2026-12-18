---
name: rancher-contribute
description: >
  Contribute to the rancher/rancher repository: local image builds, build.yaml
  and go generate, make validate/test targets, chart packaging, integration
  tests, and pull request expectations. Use when changing server/agent code,
  charts, scripts, or CI in this meta-repo.
---

# Contribute to rancher/rancher

Canonical entry points in this tree:

| Path | Role |
| --- | --- |
| `README.md` | Product overview, Docker quick start, links |
| `CONTRIBUTING.md` | Points at [Contributing to Rancher](https://ranchermanager.docs.rancher.com/contribute-to-rancher) |
| `docs/development.md` | `make quick`, Helm image overrides, CAPRKE2 local test flow |
| `docs/build.md` | `build.yaml` as single source of truth, `go generate` |
| `chart/` | Helm chart for Rancher Server |
| `scripts/` | Containerized build, package, validate, test, CI entrypoints |
| `dev-scripts/` | Host-side helpers such as `quick` |
| `.github/pull_request_template.md` | Required PR sections |
| `.agents/plugins/`, `.claude-plugin/`, `.codex-plugin/`, `skills/` | Agent skills marketplace (this plugin) |

Upstream contribution overview and related repos (types, norman, dashboard, CLI, …) live in the docs site linked from `CONTRIBUTING.md`. Developer Slack channel: `#developer` on Rancher Users Slack.

## Toolchain

- Go version: see the `go` directive in root `go.mod`.
- Docker / buildx for image builds (`make quick` uses `docker buildx`).
- Many `make` targets run inside `./scripts/container-run` (see root `Makefile`).

## Local images

From `docs/development.md`:

```shell
REPO="localhost:5000/my-test-repo/image" TAG="tag" make quick
```

Subset targets: `make quick-server`, `make quick-demo`, `make quick-agent`. Cross-build with `ARCH=amd64` (or another arch) as documented there.

## build.yaml and go generate

`build.yaml` holds component versions and related build values. After editing it:

```shell
go generate
```

Commit generated outputs (including `pkg/buildconfig/constants.go` and chart annotation updates described in `docs/build.md`). Then rebuild with `make build` or package with `make package` when testing locally.

Add new keys in camelCase in `build.yaml`; exported env vars follow `ENV_VAR` style. Dockerfile consumers take `ARG`/`ENV`; Go consumers use constants from `pkg/buildconfig`.

## Validate and unit tests

CI-oriented scripts (also reachable via `make`):

```shell
./scripts/validate          # golangci-lint (local), go mod tidy/verify, module alignment
./scripts/test              # CGO_ENABLED=0 go test -cover -tags=test ./pkg/...
```

Default `make` goal is `ci` (see `Makefile`). Prefer the project's scripts over ad-hoc lint invocations so flags stay consistent with `.golangci.json`.

## Integration and provisioning tests

- Framework notes: `tests/README.md` (Shepherd at [rancher/shepherd](https://github.com/rancher/shepherd)).
- Integration suites under `tests/v2/integration` need a running Rancher URL and an admin API token.
- Makefile helpers: `make integration-setup`, `make integration-test-local` (requires `CATTLE_TEST_CONFIG`).
- CAPRKE2 local-only flow: `make dev-env`, start Rancher (`./dev-scripts/quick` or your usual runner), `make install-caprke2-providers`, then the `go test` invocation in `docs/development.md`. Tear down with `make dev-env-cleanup`.

## Pull requests

Fill `.github/pull_request_template.md`: Issue link, Problem, Solution, Testing, Engineering Testing (manual + automated; call out None with reason and follow-up issue when applicable), QA considerations, Regressions.

File product bugs against [rancher/rancher](https://github.com/rancher/rancher/issues) even when the root cause seems to live in a dependent module, unless docs or security policy say otherwise.

## Agent marketplace files

When editing plugin packaging:

- Agent-agnostic catalog: `.agents/plugins/marketplace.json`
- Claude Code: `.claude-plugin/plugin.json` and `.claude-plugin/marketplace.json`
- Codex listing metadata: `.codex-plugin/plugin.json` (`skills` paths must stay `./`-relative)
- Shared skills: `skills/*/SKILL.md`
- Do **not** add a `.cursor-plugin` directory

Keep skill text grounded in README, `docs/`, scripts, and [ranchermanager.docs.rancher.com](https://ranchermanager.docs.rancher.com/). Do not invent make targets, flags, or Helm keys.

## Related skills

| Need | Skill |
| --- | --- |
| End-user install / ops | `rancher` |
| Rancher CLI usage | `rancher-cli` |
