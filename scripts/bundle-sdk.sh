#!/usr/bin/env bash
# Bundles the TypeScript SDK's browser entry, with Bun, into the page `sparkle mic` serves. With
# --check it only compares.
#
# Usage: scripts/bundle-sdk.sh [--check] [folder of the TypeScript SDK]
#
# The folder is a clone of sparkle-node beside this repository by default.
set -euo pipefail

check=
if [[ "${1:-}" == --check ]]; then
  check=1
  shift
fi
cli=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
sdk=${1:-${cli}/../sparkle-node}
bundle="${cli}/internal/micpage/assets/sdk.js"
if [[ ! -f "${sdk}/src/browser.ts" ]]; then
  echo "There is no TypeScript SDK in ${sdk}. Clone sparkle-node there, or name its folder." >&2
  exit 1
fi

built=$(mktemp)
trap 'rm -f "${built}"' EXIT
{
  echo "// @sparklecomputer/sdk/browser, bundled by scripts/bundle-sdk.sh. Don't edit it."
  (cd "${sdk}" && bun build src/browser.ts --target=browser --format=esm)
} >"${built}"

if [[ -n "${check}" ]]; then
  cmp "${built}" "${bundle}"
else
  cp "${built}" "${bundle}"
  chmod 644 "${bundle}"
fi
