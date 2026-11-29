#!/usr/bin/env bash
# Removes what one CI run created in the sandbox account: cleanup sweep --run,
# then issuer.sh down. It fails when cleanup leftovers still finds a role,
# policy, OIDC provider, or bucket of the run. It runs all three also when
# one fails.
#
# Usage: teardown.sh <run-id>
#
# Delete the kind cluster of the run first, so that no controller creates an
# object again. Needs AWS_REGION, AWS_ISSUER_BUCKET, and the credentials of
# the CI role. AWS_KMS_REPLICA_REGION is optional, as for cleanup sweep.
# SANDBOX_CLEANUP is a built cleanup command. Without it, the script needs Go.
set -uo pipefail

run=${1:?usage: teardown.sh <run-id>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

cleanup() {
  if [ -n "${SANDBOX_CLEANUP:-}" ]; then
    "${SANDBOX_CLEANUP}" "$@"
  else
    go run -C "${here}" ./cleanup "$@"
  fi
}

failed=0
cleanup sweep --run "${run}" || failed=1
"${here}/issuer.sh" down "${run}" || failed=1
cleanup leftovers "${run}" || failed=1
exit "${failed}"
