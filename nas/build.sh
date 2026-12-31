#!/bin/sh
# Builds the images for the NAS on this computer and packs them in images.tar.gz.
set -eu
cd "$(dirname "$0")"
docker build --platform linux/arm64 -t simple-llm-interface:arm64 .. &
app=$!
docker build --platform linux/arm64 -t simple-llm-interface-caddy:arm64 ../caddy
wait "$app" # stops here if that build failed
docker save -o images.tar simple-llm-interface:arm64 simple-llm-interface-caddy:arm64
gzip -f images.tar
ls -lh images.tar.gz
