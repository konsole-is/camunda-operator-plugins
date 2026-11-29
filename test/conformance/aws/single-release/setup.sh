#!/usr/bin/env bash
# Gives the one release aws of every controller its role in the AWS
# sandbox, with sandbox-setup.sh. It also creates the KMS key of the aws-s3
# case with-key and of s3-check.sh, with the tag cpo-ci-run, so that the
# sweep of the run schedules its deletion. The ARN of the key goes to the run
# file as AWS_KMS_KEY_ARN.
set -euo pipefail

: "${RUN_ID:?RUN_ID is not set}"
: "${AWS_REGION:?AWS_REGION is not set}"
: "${RUN_VARS:?RUN_VARS is not set}"
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

"$here/../sandbox-setup.sh" "$work"

echo "==> Creating the KMS key of the run"
key=$(aws kms create-key --region "$AWS_REGION" \
  --description "Conformance of aws-s3, run $RUN_ID" \
  --tags "TagKey=cpo-ci-run,TagValue=$RUN_ID" \
  --query KeyMetadata.Arn --output text)
[[ $key == arn:aws:kms:"$AWS_REGION":*:key/* ]] || {
  echo "aws kms create-key gave '$key', which is not a key ARN" >&2
  exit 1
}
echo "AWS_KMS_KEY_ARN=$key" >> "$RUN_VARS"
