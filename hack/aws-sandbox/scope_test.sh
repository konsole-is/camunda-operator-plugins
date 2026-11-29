#!/usr/bin/env bash
# Tests scope.sh on commits of a throwaway repository. make test-scripts
# runs it.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
git -C "$repo" init -q -b main
commit() {
  git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false commit -q --allow-empty -m "$1"
}
commit base
base=$(git -C "$repo" rev-parse HEAD)

failed=0
fail() {
  echo "FAIL: $*" >&2
  failed=1
}

# expect <conformance> <fakes> <kms-fakes> <file>... makes one commit with
# the files on base, and checks the answer for each kind of job.
expect() {
  local want=("$1" "$2" "$3") kinds=(conformance fakes kms-fakes) i got
  shift 3
  git -C "$repo" checkout -q --detach "$base"
  for f in "$@"; do
    mkdir -p "$repo/$(dirname "$f")"
    echo change > "$repo/$f"
  done
  git -C "$repo" add -A
  commit change
  for i in 0 1 2; do
    got=$(cd "$repo" && "$here/scope.sh" "${kinds[$i]}" "$base" HEAD)
    [ "$got" = "${want[$i]}" ] || fail "${kinds[$i]} of $*: '$got', want ${want[$i]}"
  done
}

# What the conformance sets run.
for f in cmd/aws/main.go internal/aws/manager.go internal/awskms/keys.go internal/awss3/x.go \
  internal/version/version.go pkg/pluginkit/setup.go charts/aws/templates/a.yaml Dockerfile \
  test/conformance/aws/multi-release/check.sh test/conformance/run.sh \
  test/kind/pod-identity-webhook.sh hack/aws-sandbox/issuer.sh hack/aws-sandbox/plugin-role.sh; do
  expect true false false "$f"
done

# What both the sets and the fakes run.
for f in go.mod go.sum .github/workflows/conformance.yml pkg/awskit/clients.go pkg/awskit/tags.go; do
  expect true true true "$f"
done

# The code of one service of AWS other than KMS.
for f in pkg/awskit/s3.go pkg/awskit/role.go; do
  expect true true false "$f"
done

# The cases and the fakes, which no plugin image holds.
expect false true true pkg/awskit/cases_test.go
expect false true true pkg/awskit/kms_cases_test.go
expect false true false pkg/awskit/s3_bucket_cases_test.go
expect false true true pkg/awskit/awsfake/kms.go
expect false true false pkg/awskit/awsfake/iam.go

# What no sandbox job runs, or what another check of the pull request runs.
for f in README.md docs/plugins/aws-kms.md charts/aws/README.md pkg/awskit/README.md Makefile \
  terraform/aws-sandbox/iam.tf test/eks/up.sh test/e2e/aws_test.go .github/workflows/eks-proof.yml \
  .github/actions/kind-tools/action.yml hack/aws-sandbox/sweep.sh hack/aws-sandbox/leftovers.sh \
  hack/aws-sandbox/eks-sweep.sh hack/aws-sandbox/issuer_test.sh internal/awskms/keys_test.go \
  internal/gatewayaccess/plugin.go cmd/aws-other/main.go charts/rustfs/values.yaml \
  test/conformance/aws/ebs-only/check.sh test/conformance/rustfs/setup.sh test/conformance/render_test.sh \
  test/conformance/scope.sh; do
  expect false false false "$f"
done

# One file is enough.
expect true false false README.md internal/awskms/keys.go
expect false true true pkg/awskit/s3_test.go pkg/awskit/kms_cases_test.go

if (cd "$repo" && "$here/scope.sh" other "$base" HEAD) > /dev/null 2>&1; then
  fail "an unknown kind of job passed"
fi
if (cd "$repo" && "$here/scope.sh" fakes none HEAD) > /dev/null 2>&1; then
  fail "a commit that git does not know passed"
fi

# The old path of a rename counts.
git -C "$repo" checkout -q --detach "$base"
mkdir -p "$repo/internal/awskms" && echo code > "$repo/internal/awskms/a.go"
git -C "$repo" add -A && commit add
old=$(git -C "$repo" rev-parse HEAD)
git -C "$repo" mv internal/awskms/a.go README.md && commit rename
got=$(cd "$repo" && "$here/scope.sh" conformance "$old" HEAD)
[ "$got" = true ] || fail "conformance of a rename: '$got', want true"

exit "$failed"
