# Rancher CLI safety and schema

Source: [Rancher CLI](https://ranchermanager.docs.rancher.com/reference-guides/cli-with-rancher/rancher-cli).

## Exit codes agents should branch on

| Code | Meaning |
| --- | --- |
| 0 | ok |
| 2 | usage / validation |
| 3 | auth |
| 4 | not-found |
| 5 | conflict / precondition |
| 6 | RBAC |
| 8 | lock-timeout |
| 9 | Prime required |
| 10 | TLS trust |
| 11 | capability unsupported |
| 14 | credential store unavailable |
| 130 | interrupted |
| 1 | generic |

Under `-o json` / `-o yaml`, errors use the same envelope with `kind: Error` and a `hint` when available.

## Schema discovery

- `rancher schema` — grouped table of contents
- `rancher schema <command|kind|group>` — one card
- `rancher schema --all -o json` — full programmatic manifest (contracts and stability)

Stability values include `stable`, `beta`, and `deprecated`. Contract values include `public` and `internal`.

## Common command groups (verify with schema)

Authentication: `auth login`, `auth logout`, `auth status`, `auth get-token`, …

Config: `config list-servers`, `config use-server`, `config add-server`, `config path`, `config status`, …

Create: `create project`, `create namespace`, `create secret`, `create resource -f`, `create token`, `create kubeconfig`, `create user`, `create cluster`, …

Apps: `app install`, `app upgrade`, `app uninstall` (Rancher runs Helm; the CLI does not invoke `helm` locally).

Always re-check `rancher schema` after upgrading the CLI; the published table is for a named release and can lag the binary.
