# Make targets and scripts

Derived from the root `Makefile` and `scripts/` / `dev-scripts/` trees. Prefer reading those files if this list drifts.

## Makefile patterns

- Most targets under `scripts/` are exposed as `make <name>` and run via `./scripts/container-run`.
- `DEV_TARGETS` from `dev-scripts/` run via `./dev-scripts/<name>`.
- Convenience wrappers: `make quick-agent`, `make quick-server`, `make quick-demo`, `make quick-binary-server`, `make quick-k3s-images`.

## Common scripts

| Script | Purpose |
| --- | --- |
| `scripts/build` | Build binaries |
| `scripts/build-server` / `scripts/build-agent` | Server / agent build pieces |
| `scripts/package` | Package images / artifacts |
| `scripts/validate` | Lint and module hygiene |
| `scripts/test` | Unit tests for `./pkg/...` |
| `scripts/ci` | CI aggregation entry |
| `scripts/go-generate` | Codegen helper used by `go generate` |
| `dev-scripts/quick` | Local quick run helper |

## Chart

- Sources: `chart/`
- Build helpers under `scripts/chart/` and `make` chart-related scripts such as `scripts/check-assets-chart-versions`

After `build.yaml` changes that affect chart image annotations, run `go generate` so `chart/Chart.yaml` stays in sync (see `docs/build.md`).
