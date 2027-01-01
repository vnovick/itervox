#!/bin/sh
# Runs `itervox review` for the review Action (action/review): the project's
# reviewers on one pull request, their verdict posted as a GitHub review.
#
# It reads the pull request once (head commit, base branch, head
# repository), refuses a fork's, fetches the head commit and the base
# branch into the checkout, then runs itervox review on that commit. The
# fetch is the only git command that sees the token, through the
# environment (GIT_CONFIG_COUNT), never the command line or git's
# configuration, and before any agent starts; itervox review itself never
# fetches and takes the token out of the environment before its reviewers
# start.
#
# Inputs (environment, never interpolated into the script): ITERVOX_PR,
# GH_TOKEN, GITHUB_REPOSITORY, GITHUB_SERVER_URL, ITERVOX_WORKFLOW,
# ITERVOX_TIMEOUT, ITERVOX_LOG_DIR, ITERVOX_REQUEST_CHANGES ("true"),
# ITERVOX_FAIL_ON_BLOCK ("true" fails the step on a blocking verdict),
# GITHUB_OUTPUT. Writes status, exit-code, verdict, review-url and summary.
# Exit status: itervox review's; 1 for a blocking verdict with
# ITERVOX_FAIL_ON_BLOCK; 2 when the pull request cannot be read or
# fetched; 5 for a fork's pull request, a checkout that kept its
# credentials, or a missing input.
set -u

pr=${ITERVOX_PR:-}
pr=${pr#\#}
case $pr in
'' | *[!0-9]*)
	echo "itervox review action: the pr input must be a pull request number (got '${ITERVOX_PR:-}')" >&2
	exit 5
	;;
esac
repo=${GITHUB_REPOSITORY:-}
if [ -z "$repo" ]; then
	echo "itervox review action: GITHUB_REPOSITORY is not set" >&2
	exit 5
fi

meta=$(gh api "repos/$repo/pulls/$pr" --jq '[.head.sha, .base.ref, (.head.repo.full_name // "")] | @tsv') || {
	echo "itervox review action: cannot read pull request #$pr" >&2
	exit 2
}
head_repo=$(printf '%s' "$meta" | cut -f3)
base=$(printf '%s' "$meta" | cut -f2)
if [ "$head_repo" != "$repo" ]; then
	echo "itervox review action: refused: pull request #$pr comes from a fork (${head_repo:-unknown})" >&2
	exit 5
fi
case $base in
'' | -* | *..* | *[!A-Za-z0-9._/-]*)
	echo "itervox review action: the base branch name '$base' is not one this action fetches" >&2
	exit 2
	;;
esac

# A checkout that kept the job's token in its git configuration (the
# actions/checkout default) would hand it to the reviewers: refused.
if git config --name-only --get-regexp '^http\..*\.extraheader$' >/dev/null 2>&1; then
	echo "itervox review action: refused: the checkout kept its credentials in git's configuration, where the reviewers could read them; check out with persist-credentials: false" >&2
	exit 5
fi

# The token reaches this one fetch through the environment only.
auth=$(printf 'x-access-token:%s' "${GH_TOKEN:-}" | base64 | tr -d '\n')
server=${GITHUB_SERVER_URL:-https://github.com}
unshallow=
if [ "$(git rev-parse --is-shallow-repository 2>/dev/null)" = true ]; then
	unshallow=--unshallow
fi
# shellcheck disable=SC2086 # $unshallow is one flag or nothing
if ! GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="http.$server/.extraheader" GIT_CONFIG_VALUE_0="AUTHORIZATION: basic $auth" \
	git fetch --no-tags --quiet $unshallow origin \
	"+refs/pull/$pr/head:refs/itervox/review/pr-$pr" "+refs/heads/$base:refs/remotes/origin/$base"; then
	echo "itervox review action: cannot fetch pull request #$pr and $base" >&2
	exit 2
fi
head=$(git rev-parse --verify --quiet "refs/itervox/review/pr-$pr^{commit}") || {
	echo "itervox review action: the fetched head of pull request #$pr is not a commit" >&2
	exit 2
}

set -- review --pr "$pr" --repo "$repo" --head-sha "$head" --json --workflow "${ITERVOX_WORKFLOW:-WORKFLOW.md}"
if [ "${ITERVOX_REQUEST_CHANGES:-false}" = true ]; then
	set -- "$@" --request-changes
fi
if [ -n "${ITERVOX_TIMEOUT:-}" ]; then
	set -- "$@" --timeout "$ITERVOX_TIMEOUT"
fi
if [ -n "${ITERVOX_LOG_DIR:-}" ]; then
	set -- "$@" --log-dir "$ITERVOX_LOG_DIR"
fi

result="${RUNNER_TEMP:-/tmp}/itervox-review-result.json"
itervox "$@" >"$result"
code=$?

status=$(jq -r '.status // "failed"' "$result" 2>/dev/null || echo failed)
verdict=$(jq -r '.verdict // ""' "$result" 2>/dev/null || true)
review_url=$(jq -r '.review_url // ""' "$result" 2>/dev/null || true)
if [ -n "${GITHUB_OUTPUT:-}" ]; then
	delim="ITERVOX_SUMMARY_$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
	{
		echo "status=$status"
		echo "exit-code=$code"
		echo "verdict=$verdict"
		echo "review-url=$review_url"
		echo "summary<<$delim"
		jq -r '.summary // ""' "$result" 2>/dev/null || true
		echo "$delim"
	} >>"$GITHUB_OUTPUT"
fi
echo "itervox review: $status${verdict:+ ($verdict)} (exit $code)${review_url:+ $review_url}"

if [ "$code" = 0 ] && [ "$verdict" = block ] && [ "${ITERVOX_FAIL_ON_BLOCK:-false}" = true ]; then
	echo "itervox review action: the reviewers asked for changes (fail-on-block)" >&2
	exit 1
fi
exit "$code"
