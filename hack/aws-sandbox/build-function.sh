#!/usr/bin/env bash
# Builds the cleanup command for the function cpo-sandbox-sweep, and prints
# {"path": "<file>"}, which the external data source of terraform/aws-sandbox
# reads.
#
# Usage: build-function.sh <file>
#
# The same source gives the same bytes on each machine, so that terraform plan
# shows a change of the function only for a change of the source: the Go
# release is the one of .tool-versions, and no setting of the caller that
# changes the binary counts.
set -euo pipefail

file=${1:?usage: build-function.sh <file>}
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
mkdir -p "$(dirname "${file}")"
file=$(cd "$(dirname "${file}")" && pwd)/$(basename "${file}")
toolchain=go$(awk '$1 == "golang" { print $2 }' "${repo}/.tool-versions")

env -u GOROOT -u GOEXPERIMENT -u GOFLAGS GOENV=off GOWORK=off GOTOOLCHAIN="${toolchain}" \
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOARM64=v8.0 \
  go build -C "${repo}" -trimpath -buildvcs=false -ldflags='-s -w' -o "${file}" ./hack/aws-sandbox/cleanup >&2
printf '{"path": "%s"}\n' "${file}"
