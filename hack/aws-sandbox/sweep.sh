#!/usr/bin/env bash
# shellcheck disable=SC2329 # the delete_* functions run through step
# Removes what CI runs left in the sandbox account: every role, managed
# policy, OIDC provider, and bucket with the tag cpo-ci-run, and schedules
# every such KMS key for deletion in 7 days.
#
#   sweep.sh --run <run-id>          what that run created, at any age
#   sweep.sh --older-than <hours>    what any run created that many hours ago
#
# It removes a policy, OIDC provider, or KMS key only when it has the tag,
# and a role only when it has the tag or the trust below. With --older-than,
# it also removes a cpo-ci-* bucket without the tag that is that many hours
# old. In both modes, it also removes a cpo-ci-* role of any run and age that
# trusts a principal that no run trusts, as trust.jq reads it. Needs AWS_REGION and the credentials of the CI
# role. With AWS_KMS_REPLICA_REGION, it also schedules the keys there, which
# hold the replicas of multi-Region keys. It exits 1 when a removal or the
# listing of a resource type failed. sweeper/sweeper.py holds the same rules
# for the hourly sweep in AWS: change both.
set -euo pipefail

run=""
hours=""
case ${1:-} in
  --run) run=${2:?} ;;
  --older-than) hours=${2:?} ;;
  *)
    echo "usage: $0 --run <run-id> | --older-than <hours>" >&2
    exit 2
    ;;
esac
: "${AWS_REGION:?}"
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
account=$(aws sts get-caller-identity --query Account --output text)

cutoff=0
if [ -n "${hours}" ]; then
  cutoff=$(($(date +%s) - hours * 3600))
fi
failed=0

# matches <tag value> <creation date> tells if the sweep removes a resource.
matches() {
  local tag=$1 created=$2
  [ -n "${tag}" ] && [ "${tag}" != None ] || return 1
  if [ -n "${run}" ]; then
    [ "${tag}" = "${run}" ]
  else
    older "${created}"
  fi
}

older() {
  [ -z "${run}" ] && [ "$(date -d "$1" +%s)" -lt "${cutoff}" ]
}

# run_tag reads the tags of a resource as JSON and prints the value of
# cpo-ci-run, or nothing. The boundary checks that key in any case, so a
# run can write it in any case.
run_tag() {
  jq -r '[(.Tags // .TagSet // [])[] | select(((.Key // .TagKey) | ascii_downcase) == "cpo-ci-run") | (.Value // .TagValue)][0] // ""'
}

# tags runs an aws call that reads the tags of one IAM resource, and prints
# them as JSON. A resource that is gone since the listing has no tags: the
# sweep of another run can delete it at the same time.
tags() {
  local err
  err=$(mktemp)
  if aws "$@" --output json 2> "${err}"; then
    rm -f "${err}"
    return 0
  fi
  if grep -q NoSuchEntity "${err}"; then
    rm -f "${err}"
    echo '{}'
    return 0
  fi
  cat "${err}" >&2
  rm -f "${err}"
  return 1
}

# step runs a delete_* function and keeps the sweep going when it fails.
step() {
  if ! "$@"; then
    echo "failed: $*" >&2
    failed=1
  fi
}

# iam_call runs an aws call and prints its output. It returns 2 when the
# resource is gone: the sweep of another run can delete it at the same time.
iam_call() {
  local err out
  err=$(mktemp)
  if out=$(aws "$@" 2> "${err}"); then
    rm -f "${err}"
    printf '%s' "${out}"
    return 0
  fi
  if grep -q NoSuchEntity "${err}"; then
    rm -f "${err}"
    return 2
  fi
  cat "${err}" >&2
  rm -f "${err}"
  return 1
}

# The delete_* functions run inside the condition of step, where errexit
# is off, so each command ends the function on its own failure.

# delete_role succeeds when the role is gone before or during its delete.
delete_role() {
  local role=$1 names p
  names=$(iam_call iam list-role-policies --role-name "${role}" --query 'PolicyNames[]' --output text) ||
    { [ $? -eq 2 ]; return; }
  for p in ${names}; do
    # A policy that is gone needs no removal. delete-role tells if the role
    # is gone too.
    iam_call iam delete-role-policy --role-name "${role}" --policy-name "${p}" > /dev/null || [ $? -eq 2 ] || return 1
  done
  names=$(iam_call iam list-attached-role-policies --role-name "${role}" --query 'AttachedPolicies[].PolicyArn' \
    --output text) || { [ $? -eq 2 ]; return; }
  for p in ${names}; do
    iam_call iam detach-role-policy --role-name "${role}" --policy-arn "${p}" > /dev/null || [ $? -eq 2 ] || return 1
  done
  iam_call iam delete-role --role-name "${role}" > /dev/null || [ $? -eq 2 ]
}

delete_policy() {
  local arn=$1 versions v
  versions=$(aws iam list-policy-versions --policy-arn "${arn}" --query 'Versions[?!IsDefaultVersion].VersionId' --output text) || return 1
  for v in ${versions}; do
    aws iam delete-policy-version --policy-arn "${arn}" --version-id "${v}" || return 1
  done
  aws iam delete-policy --policy-arn "${arn}"
}

delete_bucket() {
  local bucket=$1 objects result
  while true; do
    objects=$(aws s3api list-object-versions --bucket "${bucket}" --max-items 500 \
      --query '{Objects: [Versions[].{Key: Key, VersionId: VersionId}, DeleteMarkers[].{Key: Key, VersionId: VersionId}][] | [?Key != null]}' \
      --output json) || return 1
    [ "$(jq '.Objects | length' <<<"${objects}")" -gt 0 ] || break
    result=$(aws s3api delete-objects --bucket "${bucket}" --delete "${objects}" --output json) || return 1
    # A partial failure exits 0 and lists the objects in Errors.
    if [ "$(jq '.Errors // [] | length' <<<"${result}")" -gt 0 ]; then
      jq -r '.Errors[] | "\(.Key): \(.Code) \(.Message)"' <<<"${result}" >&2
      return 1
    fi
  done
  aws s3api delete-bucket --bucket "${bucket}"
}

delete_key() {
  local region=$1 key=$2 aliases alias
  aliases=$(aws kms list-aliases --region "${region}" --key-id "${key}" --query 'Aliases[].AliasName' --output text) || return 1
  for alias in ${aliases}; do
    aws kms delete-alias --region "${region}" --alias-name "${alias}" || return 1
  done
  aws kms schedule-key-deletion --region "${region}" --key-id "${key}" --pending-window-in-days 7 >/dev/null
}

# Roles before policies, so that the policies are detached.
if ! roles=$(aws iam list-roles --output json | jq -r -L "${here}" --arg account "${account}" \
  --slurpfile rules "${here}/sweep-rules.json" 'include "trust";
  .Roles[] | select(.RoleName | startswith("cpo-ci-"))
  | [.RoleName, .CreateDate, (.AssumeRolePolicyDocument | foreign($account; $rules[0]))] | @tsv'); then
  echo "failed to list: roles" >&2
  failed=1
fi
while read -r role created foreign; do
  [ -n "${role}" ] || continue
  if ! tag=$(tags iam list-role-tags --role-name "${role}" | run_tag); then
    failed=1
    continue
  fi
  # A run can rewrite the trust of a role of another run.
  if [ "${foreign}" = true ]; then
    echo "role ${role} (${tag:-no tag}) trusts a principal that no run trusts"
    step delete_role "${role}"
  elif matches "${tag}" "${created}"; then
    echo "role ${role} (${tag})"
    step delete_role "${role}"
  fi
done <<<"${roles}"

if ! policies=$(aws iam list-policies --scope Local --query "Policies[?starts_with(PolicyName, 'cpo-ci-')].[Arn, CreateDate]" --output text); then
  echo "failed to list: policies" >&2
  failed=1
fi
while read -r arn created; do
  [ -n "${arn}" ] || continue
  if ! tag=$(tags iam list-policy-tags --policy-arn "${arn}" | run_tag); then
    failed=1
    continue
  fi
  if matches "${tag}" "${created}"; then
    echo "policy ${arn} (${tag})"
    step delete_policy "${arn}"
  fi
done <<<"${policies}"

if ! providers=$(aws iam list-open-id-connect-providers --query 'OpenIDConnectProviderList[].Arn' --output text); then
  echo "failed to list: providers" >&2
  failed=1
fi
for arn in ${providers}; do
  # The boundary allows reads only of the providers of the issuer bucket.
  provider=$(aws iam get-open-id-connect-provider --open-id-connect-provider-arn "${arn}" \
    --output json 2>/dev/null) || continue
  created=$(jq -r .CreateDate <<<"${provider}")
  tag=$(run_tag <<<"${provider}")
  if matches "${tag}" "${created}"; then
    echo "OIDC provider ${arn} (${tag})"
    step aws iam delete-open-id-connect-provider --open-id-connect-provider-arn "${arn}"
  fi
done

if ! buckets=$(aws s3api list-buckets --query "Buckets[?starts_with(Name, 'cpo-ci-')].[Name, CreationDate]" --output text); then
  echo "failed to list: buckets" >&2
  failed=1
fi
while read -r bucket created; do
  [ -n "${bucket}" ] || continue
  # A bucket without tags answers NoSuchTagSet.
  tag=$(aws s3api get-bucket-tagging --bucket "${bucket}" --output json 2>/dev/null | run_tag) || tag=""
  untagged=false
  if [ -z "${tag}" ] || [ "${tag}" = None ]; then
    untagged=true
  fi
  # The boundary cannot keep a run from replacing the tags of a bucket.
  if matches "${tag}" "${created}" || { ${untagged} && older "${created}"; }; then
    echo "bucket ${bucket} (${tag:-no tag})"
    step delete_bucket "${bucket}"
  fi
done <<<"${buckets}"

for region in "${AWS_REGION}" ${AWS_KMS_REPLICA_REGION:-}; do
  if ! keys=$("${here}/run-keys.sh" "${region}"); then
    echo "failed to list: keys in ${region}" >&2
    failed=1
    keys=""
  fi
  while read -r key tag; do
    [ -n "${key}" ] || continue
    # KMS keeps the keys of older runs for days, and one read of each takes minutes.
    [ -z "${run}" ] || [ "${tag}" = "${run}" ] || continue
    err=$(mktemp)
    if ! metadata=$(aws kms describe-key --region "${region}" --key-id "${key}" --query 'KeyMetadata.[KeyState, CreationDate]' --output text 2>"${err}"); then
      # The tagging index can still list a key that KMS deleted.
      grep -q NotFoundException "${err}" || { cat "${err}" >&2; failed=1; }
      rm -f "${err}"
      continue
    fi
    rm -f "${err}"
    read -r state created <<<"${metadata}"
    # A primary key waits in PendingReplicaDeletion until its replicas are gone.
    case ${state} in PendingDeletion | PendingReplicaDeletion) continue ;; esac
    if matches "${tag}" "${created}"; then
      echo "KMS key ${key} in ${region} (${tag})"
      step delete_key "${region}" "${key}"
    fi
  done <<<"${keys}"
done

exit ${failed}
