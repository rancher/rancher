Norman follows a pre-release (v0.x) strategy of semver. There is no compatibility between releases, and new releases are meant to be strictly compatible with a single version of Rancher. Versions published from this repository use tags of the form `pkg/norman/vX.Y.Z` and the module path `github.com/rancher/rancher/pkg/norman`.

The code initially consolidated here is based on `github.com/rancher/norman` v0.10.2. Until a new module tag is published, consumers must not depend on the placeholder `v0.0.0` used with local replacements in this repository.

| Rancher branch | Consolidated Norman version | Matching Rancher version |
|----------------|-----------------------------|--------------------------|
| This branch | Not yet tagged | This branch's Rancher version |

The historical release lines below use the old `github.com/rancher/norman` module path:

| Norman Branch | Norman Minor version | Matching Rancher Version |
|---------------|----------------------|--------------------------|
| main | v0.10 | v2.16 |
| release/v0.9 | v0.9 | v2.15 |
| release/v0.8 | v0.8 | v2.14 |
| release/v0.7 | v0.7 | v2.13 |
| release/v0.6 | v0.6 | v2.12 |
| release/v0.5 | v0.5 | v2.11 |
| release/v0.4 | v0.4 | v2.10 |
| release/v0.3 | v0.3 | v2.9 |
| release/v0.2 | v0.2 | v2.8 |
| release/v0.1 | v0.1 | v2.7 |
