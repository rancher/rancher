# Rancher

[![Docker Pulls](https://img.shields.io/docker/pulls/rancher/rancher.svg)](https://store.docker.com/community/images/rancher/rancher)

Rancher is an open source container management platform built for organizations that deploy containers in production. Rancher makes it easy to run Kubernetes everywhere, meet IT requirements, and empower DevOps teams.

<a href="https://aws.amazon.com/marketplace/pp/prodview-yrzugbpzuukww" target="_blank" rel="noopener noreferrer">
  <img src="available-in-marketplace_white_bg.webp" alt="SUSE Rancher for EKS available in AWS marketplace" width="15%" />
</a>

## Stable Release

<!-- stable v2.16.0 DO NOT REMOVE THIS LINE -->
* v2.16.0 - `rancher/rancher:v2.16.0` / `rancher/rancher:stable` - Read the full release [notes](https://github.com/rancher/rancher/releases/tag/v2.16.0).
  
To get automated notifications of our latest release, you can watch the announcements category in our [forums](https://forums.suse.com/c/announcements/12), or subscribe to the RSS feed `https://forums.suse.com/c/announcements/12.rss`.

## Quick Start

    sudo docker run -d --restart=unless-stopped -p 80:80 -p 443:443 --privileged rancher/rancher

Open your browser to https://localhost

## Installation

See [Installing/Upgrading Rancher]([https://ranchermanager.docs.rancher.com/getting-started/installation-and-upgrade]) for all installation options.

### Minimum Requirements

* Operating Systems
  * Please see [Support Matrix](https://rancher.com/support-matrix/) for specific OS versions for each Rancher version. Note that the link will default to the support matrix for the latest version of Rancher. Use the left navigation menu to select a different Rancher version. 
* Hardware & Software
  * Please see [Installation Requirements](https://ranchermanager.docs.rancher.com/getting-started/installation-and-upgrade/installation-requirements) for hardware and software requirements.

### Using Rancher

To learn more about using Rancher, please refer to our [Rancher Documentation](https://ranchermanager.docs.rancher.com/).

## Source Code

This repo is a meta-repo used for packaging and contains the majority of Rancher codebase. For other Rancher projects and modules, [see go.mod](https://github.com/rancher/rancher/blob/release/v2.8/go.mod) for the full list.

Rancher also includes other open source libraries and projects, [see go.mod](https://github.com/rancher/rancher/blob/release/v2.8/go.mod) for the full list.

## Agent skills marketplace

This repository ships an agent-agnostic skills marketplace at [`.agents/plugins/marketplace.json`](.agents/plugins/marketplace.json), with Claude Code and Codex manifests under `.claude-plugin/` and `.codex-plugin/`. The bundled skills teach agents to install and operate Rancher Manager, use the [Rancher CLI](https://ranchermanager.docs.rancher.com/reference-guides/cli-with-rancher/rancher-cli) safely (`rancher schema`, dry-run/apply), and contribute changes using the in-repo build and test workflows.

```bash
# Codex
codex plugin marketplace add rancher/rancher
codex plugin add rancher@rancher

# Claude Code
claude plugin marketplace add rancher/rancher
claude plugin install rancher@rancher
```

If you already use the Rancher CLI, `rancher skill install` still installs the CLI's own skill content; this marketplace complements it for work in the `rancher/rancher` tree.

## Build configuration

Refer to the [build docs](docs/build.md) on how to customize the building and packaging of Rancher.

## Support, Discussion, and Community
If you need any help with Rancher, please join us at either our [Rancher forums](http://forums.rancher.com/) or [Slack](https://slack.rancher.io/) where most of our team hangs out at.

Please submit any Rancher bugs, issues, and feature requests to [rancher/rancher](https://github.com/rancher/rancher/issues).

For security issues, please first check our [security policy](https://github.com/rancher/rancher/security) and email security-rancher@suse.com instead of posting a public issue in GitHub.  You may (but are not required to) use the GPG key located on [Keybase](https://keybase.io/rancher).

# License

Copyright (c) 2014-2026 [SUSE](http://rancher.com)

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

[http://www.apache.org/licenses/LICENSE-2.0](http://www.apache.org/licenses/LICENSE-2.0)

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
