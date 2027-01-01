#!/usr/bin/env bash
#
# Test for action/review.sh (the review Action). Run: make deploy-test (or
# bash action/review_test.sh). Needs bash, git and jq.
#
# A real bare remote holds main and refs/pull/7/head; the checkout is a
# shallow clone of main, as actions/checkout makes one. `gh` is a stub that
# answers the pull request read from a fixture, and `itervox` a stub that
# records its arguments and prints a fixture result.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/review.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

fails=0
pass() { printf 'ok   %s\n' "$*"; }
fail() { printf 'FAIL %s\n' "$*"; fails=$((fails + 1)); }

g() { git -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false -c push.negotiate=false "$@"; }
g init --quiet --bare -b main "$WORK/remote.git"
g init --quiet -b main "$WORK/seed"
printf 'a\n' >"$WORK/seed/f"
g -C "$WORK/seed" add f
g -C "$WORK/seed" commit --quiet -m base
printf 'b\n' >"$WORK/seed/g"
g -C "$WORK/seed" add g
g -C "$WORK/seed" commit --quiet -m second
g -C "$WORK/seed" push --quiet "$WORK/remote.git" main
g -C "$WORK/seed" checkout --quiet -b feature
printf 'c\n' >"$WORK/seed/f"
g -C "$WORK/seed" commit --quiet -am feature
g -C "$WORK/seed" push --quiet "$WORK/remote.git" feature:refs/pull/7/head
HEAD_SHA=$(git -C "$WORK/seed" rev-parse HEAD)

mkdir -p "$WORK/bin"
cat >"$WORK/bin/gh" <<STUB
#!/bin/sh
[ "\$1" = api ] && [ "\$2" = repos/acme/widgets/pulls/7 ] || exit 1
[ -f "$WORK/meta" ] || exit 1
cat "$WORK/meta"
STUB
cat >"$WORK/bin/itervox" <<STUB
#!/bin/sh
printf '%s\n' "\$*" >"$WORK/itervox.args"
cat "$WORK/result.json"
exit \$(cat "$WORK/result.code")
STUB
chmod +x "$WORK/bin/gh" "$WORK/bin/itervox"

# fresh: a new shallow checkout of main, as a CI job has.
fresh() {
	rm -rf "$WORK/checkout" "$WORK/itervox.args"
	git clone --quiet --depth 1 "file://$WORK/remote.git" "$WORK/checkout"
	: >"$WORK/output"
}

# review <pr> [VAR=value ...]: runs review.sh in the checkout; sets $code
# and $out.
review() {
	local pr=$1
	shift
	code=0
	out=$(cd "$WORK/checkout" && env PATH="$WORK/bin:$PATH" GH_TOKEN=gho_t0ken_value GITHUB_REPOSITORY=acme/widgets \
		GITHUB_SERVER_URL=https://github.com GITHUB_OUTPUT="$WORK/output" RUNNER_TEMP="$WORK" ITERVOX_PR="$pr" "$@" \
		sh "$SCRIPT" 2>&1) || code=$?
}

printf '%s\tmain\tacme/widgets\n' "$HEAD_SHA" >"$WORK/meta"
printf '{"status":"reviewed","verdict":"approve","review_url":"https://github.com/acme/widgets/pull/7#pullrequestreview-1","summary":"## itervox review"}\n' >"$WORK/result.json"
printf '0\n' >"$WORK/result.code"

fresh
review 7
want="review --pr 7 --repo acme/widgets --head-sha $HEAD_SHA --json --workflow WORKFLOW.md"
if [ "$code" = 0 ] && [ "$(cat "$WORK/itervox.args")" = "$want" ]; then
	pass "reviews the fetched head"
else
	fail "reviews the fetched head: exit $code, args '$(cat "$WORK/itervox.args" 2>/dev/null)' ($out)"
fi
if [ "$(git -C "$WORK/checkout" rev-parse refs/itervox/review/pr-7)" = "$HEAD_SHA" ] &&
	git -C "$WORK/checkout" rev-parse --verify --quiet refs/remotes/origin/main >/dev/null &&
	[ "$(git -C "$WORK/checkout" rev-parse --is-shallow-repository)" = false ]; then
	pass "fetches the head commit and the base branch, unshallowed"
else
	fail "fetches the head commit and the base branch, unshallowed"
fi
b64=$(printf 'x-access-token:%s' gho_t0ken_value | base64 | tr -d '\n')
if git -C "$WORK/checkout" config --get-regexp 'extraheader' >/dev/null ||
	grep -qF -e 't0ken' -e "$b64" "$WORK/checkout/.git/config"; then
	fail "the token landed in git's configuration"
else
	pass "the token never lands in git's configuration"
fi
if grep -qx 'status=reviewed' "$WORK/output" && grep -qx 'verdict=approve' "$WORK/output" &&
	grep -qx 'review-url=https://github.com/acme/widgets/pull/7#pullrequestreview-1' "$WORK/output" &&
	grep -qx '## itervox review' "$WORK/output"; then
	pass "writes the step outputs"
else
	fail "writes the step outputs: $(cat "$WORK/output")"
fi

fresh
review '#7' ITERVOX_REQUEST_CHANGES=true ITERVOX_TIMEOUT=20m ITERVOX_LOG_DIR=logs ITERVOX_WORKFLOW=ci/WORKFLOW.md
want="review --pr 7 --repo acme/widgets --head-sha $HEAD_SHA --json --workflow ci/WORKFLOW.md --request-changes --timeout 20m --log-dir logs"
if [ "$code" = 0 ] && [ "$(cat "$WORK/itervox.args")" = "$want" ]; then
	pass "passes the inputs on"
else
	fail "passes the inputs on: args '$(cat "$WORK/itervox.args" 2>/dev/null)'"
fi

printf '{"status":"reviewed","verdict":"block","summary":""}\n' >"$WORK/result.json"
fresh
review 7
if [ "$code" = 0 ]; then
	pass "a blocking verdict passes by default"
else
	fail "a blocking verdict passes by default: exit $code"
fi
fresh
review 7 ITERVOX_FAIL_ON_BLOCK=true
if [ "$code" = 1 ] && [[ $out == *"asked for changes (fail-on-block)"* ]]; then
	pass "fail-on-block fails a blocking verdict"
else
	fail "fail-on-block fails a blocking verdict: exit $code ($out)"
fi

printf '{"status":"failed","message":"x"}\n' >"$WORK/result.json"
printf '2\n' >"$WORK/result.code"
fresh
review 7
if [ "$code" = 2 ] && grep -qx 'status=failed' "$WORK/output"; then
	pass "itervox's exit code is the step's"
else
	fail "itervox's exit code is the step's: exit $code"
fi

# refusals: nothing reaches itervox.
refused() { # refused <name> <want exit> <want output> <pr> [VAR=value ...]
	local name=$1 want=$2 needle=$3
	shift 3
	fresh
	review "$@"
	if [ "$code" = "$want" ] && [[ $out == *"$needle"* ]] && [ ! -e "$WORK/itervox.args" ]; then
		pass "$name"
	else
		fail "$name: exit $code ($out)"
	fi
}
printf '%s\tmain\tmallory/widgets\n' "$HEAD_SHA" >"$WORK/meta"
refused "a fork's pull request is refused" 5 "comes from a fork (mallory/widgets)" 7
printf '%s\tmain:refs/heads/x\tacme/widgets\n' "$HEAD_SHA" >"$WORK/meta"
refused "an odd base branch is refused" 2 "is not one this action fetches" 7
printf '%s\tmain\tacme/widgets\n' "$HEAD_SHA" >"$WORK/meta"
fresh
git -C "$WORK/checkout" config http.https://github.com/.extraheader "AUTHORIZATION: basic eHl6"
code=0
out=$(cd "$WORK/checkout" && env PATH="$WORK/bin:$PATH" GH_TOKEN=gho_t0ken_value GITHUB_REPOSITORY=acme/widgets \
	GITHUB_OUTPUT="$WORK/output" RUNNER_TEMP="$WORK" ITERVOX_PR=7 sh "$SCRIPT" 2>&1) || code=$?
if [ "$code" = 5 ] && [[ $out == *"persist-credentials: false"* ]] && [ ! -e "$WORK/itervox.args" ] &&
	! git -C "$WORK/checkout" rev-parse --verify --quiet refs/itervox/review/pr-7 >/dev/null; then
	pass "a checkout that kept its credentials is refused before the fetch"
else
	fail "a checkout that kept its credentials is refused before the fetch: exit $code ($out)"
fi
rm -f "$WORK/meta"
refused "an unreadable pull request" 2 "cannot read pull request #7" 7
refused "a pr input that is not a number" 5 "must be a pull request number" 'abc'

if [ "$fails" -ne 0 ]; then
	printf '%d review case(s) failed\n' "$fails"
	exit 1
fi
printf 'review: all cases passed\n'
