#!/usr/bin/env bash
# Tests build-function.sh with a stub of go, in a copy of its files. make
# test-scripts runs it.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/repo/hack/aws-sandbox" "$work/path"
cp "$here/build-function.sh" "$work/repo/hack/aws-sandbox/"
tools=$work/repo/.tool-versions

# The stub writes its arguments and its environment, prints a line as a build
# can, and writes the file of -o.
cat > "$work/path/go" << 'STUB'
#!/usr/bin/env bash
echo "$*" > "$WORK/args"
env > "$WORK/env"
echo "a line of the build"
while [ $# -gt 1 ]; do
  [ "$1" != -o ] || echo binary > "$2"
  shift
done
STUB
chmod +x "$work/path/go"
export WORK=$work PATH="$work/path:$PATH"

failed=0
fail() {
  echo "FAIL $1: $2" >&2
  failed=1
}

# build <file> runs the script with settings of the caller that change a build.
build() {
  rm -f "$work/args" "$work/env"
  GOFLAGS=-race GOFIPS140=latest GOEXPERIMENT=x GOROOT=/x GO111MODULE=off GO_EXTLINK_ENABLED=1 GODEBUG=x=1 \
    GOENV=/x GOWORK=/x GOTOOLCHAIN=go1.0 CGO_ENABLED=1 GOOS=plan9 GOARCH=386 GOARM64=v9.0 \
    "$work/repo/hack/aws-sandbox/build-function.sh" "$1" 2> /dev/null
}

name="the output"
printf 'golang 1.27.4\nhelm 4.3.2\n' > "$tools"
file="$work/out \"x\\y/bootstrap"
out=$(build "$file")
code=$?
[ "$code" -eq 0 ] || fail "$name" "exit $code, want 0"
[ "$(jq -r .path <<< "$out")" = "$file" ] || fail "$name" "printed '$out', want the path $file"
[ "$(jq -r 'keys | join(" ")' <<< "$out")" = path ] || fail "$name" "printed '$out', want only the path"
[ "$(cat "$file")" = binary ] || fail "$name" "wrote no binary"

name="the settings of the caller"
for want in GOFIPS140=off GOENV=off GOWORK=off GOTOOLCHAIN=go1.27.4 CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOARM64=v8.0; do
  grep -qx "$want" "$work/env" || fail "$name" "no $want in '$(grep -E "^${want%%=*}=" "$work/env")'"
done
! grep -E '^(GOFLAGS|GOEXPERIMENT|GOROOT|GO111MODULE|GO_EXTLINK_ENABLED|GODEBUG)=' "$work/env" ||
  fail "$name" "kept a setting of the caller"
for want in -trimpath -buildvcs=false "-C $work/repo"; do
  grep -qF -- "$want" "$work/args" || fail "$name" "no $want in '$(cat "$work/args")'"
done

name="a relative file"
out=$(cd "$work" && build rel/bootstrap)
[ "$(jq -r .path <<< "$out")" = "$work/rel/bootstrap" ] || fail "$name" "printed '$out'"

name="no golang line"
echo 'helm 4.3.2' > "$tools"
out=$(build "$work/b" 2>&1)
code=$?
[ "$code" -ne 0 ] || fail "$name" "exit 0, want a failure"
[ ! -e "$work/args" ] || fail "$name" "built without a Go release"
[ -z "$out" ] || fail "$name" "printed '$out', want nothing"

name="a build that fails"
printf 'golang 1.27.4\n' > "$tools"
printf '#!/usr/bin/env bash\nexit 3\n' > "$work/path/go"
out=$(build "$work/b")
code=$?
[ "$code" -ne 0 ] || fail "$name" "exit 0, want a failure"
[ -z "$out" ] || fail "$name" "printed '$out', want nothing"

name="no argument"
"$work/repo/hack/aws-sandbox/build-function.sh" > /dev/null 2>&1 && fail "$name" "exit 0, want a failure"

exit "$failed"
