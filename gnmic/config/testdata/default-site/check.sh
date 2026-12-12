#!/usr/bin/env bash
# Runs the default-site processor from gnmic/config/mdt.yaml over default-site.jsonl (one event with a site, one without)
# and diffs the output with expected/default.json (keys sorted). Same setup as panos_xml/check.sh: the gnmic image the
# stack uses, /app/config mounted from gnmic/config.
#   gnmic/config/testdata/default-site/check.sh               (needs podman and jq)
set -euo pipefail
dir=$(cd "$(dirname "$0")" && pwd)
cfg=$(cd "$dir/../.." && pwd)
img=${GNMIC_IMAGE:-ghcr.io/openconfig/gnmic:0.50.0}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
podman run --rm --entrypoint /app/gnmic -v "$cfg":/app/config:ro,z -v "$dir":/fx:ro,z "$img" \
  --config /app/config/mdt.yaml processor --name default-site --input /fx/default-site.jsonl > "$tmp/default.json"
if diff -u <(jq -S . "$dir/expected/default.json") <(jq -S . "$tmp/default.json"); then
  echo "ok   default-site"
else
  echo "FAIL default-site"; exit 1
fi
