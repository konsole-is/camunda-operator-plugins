#!/usr/bin/env bash
# Tests teardown.sh and eks-teardown.sh with stubs of the cleanup command, of
# go, and of issuer.sh, in a copy of this directory. make test-scripts runs it.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$here/teardown.sh" "$here/eks-teardown.sh" "$work/"

# Each stub writes its name and arguments to calls. The exit code is in the
# file <what it runs>.code, 0 without it.
cat > "$work/built" << 'STUB'
#!/usr/bin/env bash
echo "cleanup $*" >> "$WORK/calls"
echo "${AWS_KMS_REPLICA_REGION:-none}" >> "$WORK/regions"
exit "$(cat "$WORK/$1.code" 2> /dev/null || echo 0)"
STUB
cat > "$work/issuer.sh" << 'STUB'
#!/usr/bin/env bash
echo "issuer $*" >> "$WORK/calls"
exit "$(cat "$WORK/issuer.code" 2> /dev/null || echo 0)"
STUB
mkdir "$work/path"
cat > "$work/path/go" << 'STUB'
#!/usr/bin/env bash
echo "go $*" >> "$WORK/calls"
STUB
chmod +x "$work/built" "$work/issuer.sh" "$work/path/go"
export WORK=$work SANDBOX_CLEANUP=$work/built

failed=0
fail() {
  echo "FAIL $1: $2" >&2
  failed=1
}

# teardown <script> <code> <calls> checks one run of a script.
teardown() {
  rm -f "$work/calls"
  "$work/$1" cpo-ci-1-1-eks > /dev/null 2>&1
  local code=$?
  [ "$code" -eq "$2" ] || fail "$name" "exit $code, want $2"
  [ "$(cat "$work/calls")" = "$3" ] || fail "$name" "ran '$(cat "$work/calls")', want '$3'"
}

kind="cleanup sweep --run cpo-ci-1-1-eks
issuer down cpo-ci-1-1-eks
cleanup leftovers cpo-ci-1-1-eks"
eks="cleanup eks-sweep --run cpo-ci-1-1-eks
cleanup sweep --run cpo-ci-1-1-eks
cleanup leftovers --eks cpo-ci-1-1-eks"

name="a run that left nothing"
teardown teardown.sh 0 "$kind"
teardown eks-teardown.sh 0 "$eks"

for part in sweep issuer leftovers; do
  name="a teardown where $part fails"
  echo 1 > "$work/$part.code"
  teardown teardown.sh 1 "$kind"
  rm "$work/$part.code"
done

for part in eks-sweep sweep leftovers; do
  name="an EKS teardown where $part fails"
  echo 1 > "$work/$part.code"
  teardown eks-teardown.sh 1 "$eks"
  rm "$work/$part.code"
done

name="the replica region"
rm -f "$work/regions"
AWS_KMS_REPLICA_REGION=eu-central-1 "$work/eks-teardown.sh" cpo-ci-1-1-eks > /dev/null 2>&1
[ "$(sort -u "$work/regions")" = none ] || fail "$name" "an EKS teardown reads $(sort -u "$work/regions")"
rm -f "$work/regions"
AWS_KMS_REPLICA_REGION=eu-central-1 "$work/teardown.sh" cpo-ci-1-1-1 > /dev/null 2>&1
[ "$(sort -u "$work/regions")" = eu-central-1 ] || fail "$name" "a teardown reads $(sort -u "$work/regions")"

name="a teardown without a built command"
unset SANDBOX_CLEANUP
PATH=$work/path:$PATH
teardown teardown.sh 0 "${kind//cleanup/go run -C $work ./cleanup}"
teardown eks-teardown.sh 0 "${eks//cleanup/go run -C $work ./cleanup}"

name="a run ID that does not match"
rm -f "$work/calls"
"$work/eks-teardown.sh" BAD > /dev/null 2>&1
code=$?
[ "$code" -eq 2 ] || fail "$name" "exit $code, want 2"
[ ! -e "$work/calls" ] || fail "$name" "ran '$(cat "$work/calls")'"

exit "$failed"
