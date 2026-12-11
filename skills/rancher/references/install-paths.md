# Rancher install paths

Grounded pointers only. Prefer the live docs when versions change.

## Single-node Docker

- README quick start: `docker run ... --privileged rancher/rancher`
- Docs: [Rancher on a single node with Docker](https://ranchermanager.docs.rancher.com/pages-for-subheaders/rancher-on-a-single-node-with-docker)

## Helm / HA

- Chart in this repo: `chart/` (`chart/README.md`, `chart/values.yaml`)
- Published charts: `https://releases.rancher.com/server-charts/latest` (and other channels described in docs)
- Docs: [Install upgrade on a Kubernetes cluster](https://ranchermanager.docs.rancher.com/getting-started/installation-and-upgrade/install-upgrade-on-a-kubernetes-cluster)
- Namespace for the server chart: `cattle-system`

## Local custom image

From `docs/development.md`:

```shell
REPO="localhost:5000/my-test-repo/image" TAG="tag" make quick
```

Images: `${REPO}/rancher-server:${TAG}`, `${REPO}/rancher:${TAG}`, `${REPO}/rancher-agent:${TAG}`.

Helm override example from the same doc:

```shell
helm upgrade --install rancher/rancher \
  --namespace cattle-system \
  --create-namespace \
  --set rancherImage="my-test-repo/image" \
  --set rancherImageTag="dev-tag"
```
