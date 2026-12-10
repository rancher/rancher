#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
tags=$'v0.16.0\nv0.16.4\nv0.16.5-rc.1\nv0.17.0\nv0x16.9\nv0.16x4'
expected=$'v0.16.0\nv0.16.4\nv0.16.5-rc.1'
actual="$(printf '%s\n' "${tags}" | bash "${script_dir}/filter-release-tags.sh" v0.16)"

if [[ "${actual}" != "${expected}" ]]; then
  printf 'Expected:\n%s\nActual:\n%s\n' "${expected}" "${actual}" >&2
  exit 1
fi

if printf '%s\n' 'v0.17.1' | bash "${script_dir}/filter-release-tags.sh" v0.16 >/dev/null; then
  echo 'A different minor version was accepted' >&2
  exit 1
fi

if printf '%s\n' 'v0x16.4' | bash "${script_dir}/filter-release-tags.sh" v0.16 >/dev/null; then
  echo 'A malformed tag matched the numeric minor version' >&2
  exit 1
fi

if bash "${script_dir}/filter-release-tags.sh" v0x16 <<< 'v0x16.4' >/dev/null 2>&1; then
  echo 'Malformed base minor version was accepted' >&2
  exit 1
fi

echo 'Release tag filter tests passed'
