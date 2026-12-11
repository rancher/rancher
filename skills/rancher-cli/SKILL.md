---
name: rancher-cli
description: >
  Use the Rancher CLI (rancher/rancher-cli), the experimental agent-oriented
  CLI for Rancher Manager v2.14+. Use when authenticating with API keys,
  discovering commands via rancher schema, creating or mutating resources with
  dry-run/apply/--yes, emitting kubeconfigs, or installing the CLI's own agent
  skill. Do not confuse this with building the rancher/rancher server binary.
---

# Rancher CLI

The Rancher CLI is released separately from this repository ([rancher/rancher-cli](https://github.com/rancher/rancher-cli)). It targets Rancher Manager v2.14 and later. Commands, flags, and output can change between CLI releases. Canonical reference: [Rancher CLI docs](https://ranchermanager.docs.rancher.com/reference-guides/cli-with-rancher/rancher-cli).

For the live command catalog on an installed binary, prefer `rancher schema` over memorized lists.

## Install

Linux / macOS:

```shell
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/rancher/rancher-cli/main/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/rancher/rancher-cli/main/install.ps1 | iex
```

Put the install bin directory on `PATH`. Optional installer flags documented upstream include `--version`, `--pre`, `--bin-dir`, `--verify-attestation`, and `--dry-run`.

The installer also places `rancher-credential-vault`. Both `rancher` and `rancher-credential-vault` must be present for credential-helper flows.

## Agent skill from the CLI

The CLI ships its own Agent Skills content. Install it into local coding-agent harnesses with:

```shell
rancher skill install
rancher skill status
```

`rancher skill uninstall` removes only skills that the CLI installed. This marketplace plugin's skills complement that content; they do not replace `rancher skill install`.

## Quickstart

API keys are `access-key:secret-key`. Never put secrets on the command line; use the prompt or stdin.

```shell
rancher auth login prod --url https://rancher.example.com
# or:
echo "<access-key>:<secret-key>" | rancher auth login prod --url https://rancher.example.com --token-stdin

rancher auth status
rancher get clusters
```

Discover commands and contracts:

```shell
rancher schema
rancher schema delete project
rancher schema --search kubeconfig
rancher schema --all -o json
```

## Safety model (mutating commands)

Mutating commands do not write unless you opt in:

1. `--dry-run` previews the change (needs the same RBAC verb as the write).
2. `--apply` executes the mutation.
3. Destructive changes also need `--yes` with `--apply` (deletes, revokes, shown-once secrets such as `create token` / `create kubeconfig`).
4. Deprecated writes need `--allow-deprecated`.

Example:

```shell
rancher create project web --cluster c-m-abc123 --dry-run
rancher create project web --cluster c-m-abc123 --apply
```

Output formats: `-o table` (default), `wide`, `json`, `yaml`, `name`, `template=...`. Prefer `-o json` for agents (`apiVersion: cli.rancher.io/v1`).

## Kubeconfig

Local exec-credential kubeconfig (no long-lived token on disk):

```shell
rancher kubeconfig --cluster <cluster>
```

Server-side embedded kubeconfig (Dashboard-style, shown once):

```shell
rancher create kubeconfig [--clusters ...] --apply --yes
```

## Config and credentials

- Config directory: `--config` / `-c`, else `RANCHER_CLI_CONFIG_DIR`, else `$XDG_CONFIG_HOME/rancher` (platform defaults in the docs).
- Credential stores: keychain / file / auto / `exec:<helper>` (see docs). In headless CI, set `RANCHER_CLI_CREDENTIAL_STORE=file` before first login, or use `RANCHER_CLI_TOKEN` to bypass store lookup.

## Related skills

| Need | Skill |
| --- | --- |
| Install or operate Rancher Manager | `rancher` |
| Change the rancher/rancher server repository | `rancher-contribute` |
