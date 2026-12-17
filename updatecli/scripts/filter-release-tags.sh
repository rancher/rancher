#!/usr/bin/env bash
set -euo pipefail

base_minor="${1:?Usage: filter-release-tags.sh <base-minor-version>}"
if [[ ! "${base_minor}" =~ ^v[0-9]+\.[0-9]+$ ]]; then
  echo "Invalid base minor version: ${base_minor}" >&2
  exit 2
fi

escaped_base_minor="${base_minor//./\\.}"
grep -E "^${escaped_base_minor}[.][0-9]+(-.*)?$"
