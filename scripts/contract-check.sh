#!/usr/bin/env bash
# Compare each copy of the contract with contract/ of this checkout. It does not write.
# With no copy folder, it also compares the fixtures of the shim.
# Usage: contract-check.sh [<copy folder>...]
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
src="$root/contract"

copies=("$@")
if [ $# -eq 0 ]; then
  copy="$root/../cloud/src/contract"
  if [ -d "$copy" ]; then
    copies+=("$copy")
  else
    echo "contract-check: skip $copy: no folder."
  fi
  shim="$root/../oversire/Tests/OverSireShimTests/fixtures"
  [ -d "$shim" ] || echo "contract-check: skip $shim: no folder."
  if [ ${#copies[@]} -eq 0 ] && [ ! -d "$shim" ]; then
    echo "contract-check: no copy to compare." >&2
    exit 2
  fi
fi

status=0
if [ -d "${shim:-}" ]; then
  for name in notice status-light popover; do
    if ! diff -r "$src/fixtures/$name" "$shim/$name"; then
      status=1
      echo "contract-check: copy $src/fixtures/$name to $shim/$name again." >&2
    fi
  done
fi
for copy in ${copies[@]+"${copies[@]}"}; do
  if [ ! -d "$copy" ]; then
    echo "contract-check: no folder $copy." >&2
    exit 2
  fi
  same=1
  for part in schema fixtures prompts; do
    diff -r "$src/$part" "$copy/$part" || same=0
  done
  if [ "$same" -eq 1 ]; then
    echo "contract-check: $copy is the same as $src."
    continue
  fi
  status=1
  cat >&2 <<MSG

contract-check: $copy is not the same as $src.
Copy the contract again:
  rm -rf "$copy/schema" "$copy/fixtures" "$copy/prompts"
  cp -R "$src/schema" "$src/fixtures" "$src/prompts" "$copy/"
Then run the tests of that repo and commit.
MSG
done
exit "$status"
