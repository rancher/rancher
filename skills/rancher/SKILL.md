---
name: rancher
description: >
  Install, upgrade, and operate Rancher Manager (this repository's product).
  Use when the user asks how to run Rancher with Docker or Helm, what the
  stable image tags are, where official docs live, how to gather Rancher
  logs, or how Rancher relates to Kubernetes clusters. Prefer this skill for
  product install and ops questions. For the separate Rancher CLI agent
  workflow, load rancher-cli. For changing this codebase, load
  rancher-contribute.
---

# Rancher

Rancher is an open source container management platform for organizations that deploy containers in production. This repository (`rancher/rancher`) is the packaging and majority-of-codebase meta-repo for Rancher Manager.

Official product docs: [Rancher Documentation](https://ranchermanager.docs.rancher.com/).

## Docker quick start

From the repository README (single-node demo; not a production HA install):

```shell
sudo docker run -d --restart=unless-stopped -p 80:80 -p 443:443 --privileged rancher/rancher
```

Open the UI at `https://localhost`. Stable tags are published on the README (for example `rancher/rancher:stable` and the current release notes link).

## Helm install (Kubernetes)

Production installs use Helm on a dedicated Kubernetes cluster. The chart shipped in this repo under `chart/` matches that path. High-level steps from `chart/README.md`:

```shell
helm repo add rancher-latest https://releases.rancher.com/server-charts/latest
kubectl create namespace cattle-system
```

Choose TLS (`ingress.tls.source=rancher`, Let's Encrypt, or your own certs), install cert-manager when required, then:

```shell
helm install rancher rancher-latest/rancher \
  --namespace cattle-system \
  --set hostname=rancher.my.org
```

Requirements, OS support, and HA guidance:

- [Installation requirements](https://ranchermanager.docs.rancher.com/getting-started/installation-and-upgrade/installation-requirements)
- [Support matrix](https://rancher.com/support-matrix/)
- [Install / upgrade on a Kubernetes cluster](https://ranchermanager.docs.rancher.com/getting-started/installation-and-upgrade)

Custom images built from this tree use `rancherImage` / `rancherImageTag` (see `docs/development.md`).

## Logs when filing issues

Docker install (from contributing docs):

```shell
docker logs --timestamps $(docker ps | grep -E "rancher/rancher:|rancher/rancher " | awk '{ print $1 }')
```

Kubernetes install:

```shell
kubectl -n cattle-system logs -l app=rancher --timestamps=true
```

Bugs and feature requests go to [rancher/rancher issues](https://github.com/rancher/rancher/issues). Security reports follow the [security policy](https://github.com/rancher/rancher/security) (email security-rancher@suse.com); do not file public issues for vulnerabilities.

## API and UI

- Manager UI source is [rancher/dashboard](https://github.com/rancher/dashboard/), not this repo.
- API overview: [API reference](https://ranchermanager.docs.rancher.com/api/api-reference) and [API tokens](https://ranchermanager.docs.rancher.com/api/api-tokens). Not every Rancher resource is exposed on the Kubernetes API surface yet; confirm the resource in the live docs before inventing endpoints.

## Related skills

| Need | Skill |
| --- | --- |
| Rancher CLI (`rancher` binary, dry-run/apply, schema) | `rancher-cli` |
| Build, test, or change this repository | `rancher-contribute` |

## Do not invent

Only document commands, flags, image names, and Helm keys that appear in this repository or in [ranchermanager.docs.rancher.com](https://ranchermanager.docs.rancher.com/). If unsure, open the linked doc page or run the project's own `--help` / `rancher schema` rather than guessing.
