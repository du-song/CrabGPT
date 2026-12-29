#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
mkdir -p .state
stage=$(mktemp -d .state/build.XXXXXXXX)
export GOCACHE="$PWD/.cache/go"
export CGO_ENABLED=1
go test -count=1 ./...
go build -trimpath -o "$stage/bridge" .
chmod 700 "$stage/bridge"
if command -v sha256sum >/dev/null 2>&1; then
  digest=$(sha256sum "$stage/bridge")
else
  digest=$(shasum -a 256 "$stage/bridge")
fi
printf '%s\n' "${digest%% *}" > "$stage/sha256"
mkdir -p .state/release
mv "$stage/bridge" .state/release/bridge
mv "$stage/sha256" .state/release/sha256
rmdir "$stage"
echo 'Staged. In ordinary WhatsApp chat, type "apply bridge update".'
