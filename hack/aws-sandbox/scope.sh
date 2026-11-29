#!/usr/bin/env bash
# Prints true when a pull request changes what an AWS sandbox job of
# .github/workflows/conformance.yml tests, and false when it does not.
#   conformance  the aws conformance sets
#   fakes        the shared cases of pkg/awskit
#   kms-fakes    the KMS cases among them
# Each run leaves KMS keys that AWS keeps for at least 7 days, so this is a
# list of what counts, and a file that is not in it counts as no change. The
# cleanup scripts, the Makefile, and the kind setup do not count: their own
# tests or the kind jobs run them, and a push to main runs every sandbox job.
#
# Usage: scope.sh <conformance|fakes|kms-fakes> <base commit> <head commit>
set -euo pipefail

kind=${1:?usage: scope.sh <conformance|fakes|kms-fakes> <base> <head>}
base=${2:?usage: scope.sh <conformance|fakes|kms-fakes> <base> <head>}
head=${3:?usage: scope.sh <conformance|fakes|kms-fakes> <base> <head>}

both='go\.(mod|sum)$|\.github/workflows/conformance\.yml$'
conformance="^($both|Dockerfile$|cmd/aws/|internal/(aws[a-z0-9]*|version)/|pkg/|charts/aws/"
conformance+='|test/conformance/(aws/|(run|render|role-prefix)\.sh$)|test/kind/pod-identity-webhook\.sh$'
conformance+='|hack/aws-sandbox/(issuer|plugin-role)\.sh$)'
fakes="^($both|pkg/awskit/)"

# Both paths of a rename count.
files=$(git diff --no-renames --name-only "$base...$head" | sed '/\.md$/d')
case "$kind" in
  conformance) files=$(sed -E '/_test\.(go|sh)$/d; \#^(test/conformance/aws/ebs-only|pkg/awskit/awsfake)/#d' <<< "$files") want=$conformance ;;
  fakes) want=$fakes ;;
  kms-fakes) files=$(sed -E '\#^pkg/awskit/(.*/)?(cloudwatch|eks|iam|podidentity|role|s3|sts)[^/]*\.go$#d' <<< "$files") want=$fakes ;;
  *) echo "scope.sh: no kind of job '$kind'" >&2; exit 1 ;;
esac
if grep -qE "$want" <<< "$files"; then
  echo true
else
  echo false
fi
