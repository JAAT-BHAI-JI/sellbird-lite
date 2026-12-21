#!/usr/bin/env bash
set -euo pipefail
rm -rf /tmp/sbchunks
mkdir -p /tmp/sbchunks
split -b 600k /tmp/sellbird-linux-arm64.gz /tmp/sbchunks/part_
sha256sum /tmp/sellbird-linux-arm64.gz
ls -lh /tmp/sbchunks/
