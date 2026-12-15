#!/usr/bin/env bash
# Runs the optics processors from gnmic/config/mdt.yaml over the fixtures in this directory and diffs the output with
# expected/<name>.json (keys sorted). xe_xcvr: xe-xcvr-normalize (IOS-XE); nx_xcvr: nx-normalize-interfaces (NX-OS).
# Same setup as panos_xml/check.sh: the gnmic image the stack uses, /app/config mounted from gnmic/config.
#   gnmic/config/testdata/xcvr/check.sh               (needs podman and jq)
set -euo pipefail
dir=$(cd "$(dirname "$0")" && pwd)
cfg=$(cd "$dir/../.." && pwd)
img=${GNMIC_IMAGE:-ghcr.io/openconfig/gnmic:0.50.0}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0
for name in xe_xcvr nx_xcvr; do
  proc=xe-xcvr-normalize
  [[ "$name" == nx_xcvr ]] && proc=nx-normalize-interfaces
  podman run --rm --entrypoint /app/gnmic -v "$cfg":/app/config:ro,z -v "$dir":/fx:ro,z "$img" \
    --config /app/config/mdt.yaml processor --name "$proc" --input "/fx/$name.jsonl" > "$tmp/$name.json"
  if diff -u <(jq -S . "$dir/expected/$name.json") <(jq -S . "$tmp/$name.json"); then
    echo "ok   $name"
  else
    echo "FAIL $name"; fail=1
  fi
done
exit $fail
