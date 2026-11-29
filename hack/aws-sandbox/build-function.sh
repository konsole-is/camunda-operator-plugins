#!/usr/bin/env bash
# Builds the cleanup command for the function cpo-sandbox-sweep, and prints
# {"path": "<file>"}, which the external data source of terraform/aws-sandbox
# reads.
#
# Usage: build-function.sh <file>
#
# Needs Go and jq. The build uses the Go release of .tool-versions and fixes
# each setting of the go command that changes the binary, so one source gives
# the same bytes on each machine. A change of that release changes them.
set -euo pipefail

file=${1:?usage: build-function.sh <file>}
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
release=$(awk '$1 == "golang" { print $2 }' "${repo}/.tool-versions")
if [ -z "${release}" ]; then
  echo "${repo}/.tool-versions names no Go release" >&2
  exit 1
fi
mkdir -p "$(dirname "${file}")"
file=$(cd "$(dirname "${file}")" && pwd)/$(basename "${file}")

env -u GOROOT -u GOEXPERIMENT -u GOFLAGS -u GO111MODULE -u GO_EXTLINK_ENABLED -u GODEBUG \
  GOENV=off GOWORK=off GOTOOLCHAIN="go${release}" GOFIPS140=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOARM64=v8.0 \
  go build -C "${repo}" -trimpath -buildvcs=false -ldflags='-s -w' -o "${file}" ./hack/aws-sandbox/cleanup >&2
jq -cn --arg path "${file}" '{path: $path}'
