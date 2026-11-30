#!/usr/bin/env bash
# Removes what one EKS run created in the sandbox account: cleanup eks-sweep
# --run for the node, the cluster, the volumes, the images, and the schedules,
# then cleanup sweep --run for the hub role and the KMS key. It fails when
# cleanup leftovers --eks still finds anything of the run. It runs all three
# also when one fails, so a run ID can be torn down again until it exits 0.
#
# Usage: eks-teardown.sh <run-id>
#
# Needs AWS_REGION, AWS_EKS_VPC_ID, and the credentials of the role
# cpo-sandbox-eks or of an administrator. SANDBOX_CLEANUP is a built cleanup
# command. Without it, the script needs Go.
set -uo pipefail

run=${1:-}
if ! [[ ${run} =~ ^cpo-ci-[a-z0-9-]{1,40}$ ]]; then
  echo "usage: eks-teardown.sh <run-id>, where the run ID matches cpo-ci-[a-z0-9-]{1,40}: ${run}" >&2
  exit 2
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# The role cpo-sandbox-eks may read no key outside AWS_REGION, and an EKS run
# creates none there.
unset AWS_KMS_REPLICA_REGION

cleanup() {
  if [ -n "${SANDBOX_CLEANUP:-}" ]; then
    "${SANDBOX_CLEANUP}" "$@"
  else
    go run -C "${here}" ./cleanup "$@"
  fi
}

failed=0
cleanup eks-sweep --run "${run}" || failed=1
cleanup sweep --run "${run}" || failed=1
cleanup leftovers --eks "${run}" || failed=1
exit "${failed}"
