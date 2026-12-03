#!/usr/bin/env bash
# OverSire verify guard: tells if a local Verify pass or an earlier CI pass covers the tree of this commit.
# It never fails the job. It always exits 0 and writes covered and reason to $GITHUB_OUTPUT.
# Needs gh and jq. The inputs come in the env (see action.yml). GUARD_POLL sets the poll interval in seconds (default 5).
set -uo pipefail

covered=false
reason=""
job="${INPUT_JOB:-}"
repo="${GITHUB_REPOSITORY:-}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

finish() {
	reason="$(printf '%s' "$reason" | tr '\r\n' '  ' | cut -c1-300)"
	if [ "$covered" = true ]; then
		msg="covered: $reason"
		msg="${msg//%/%25}"
		echo "::notice title=OverSire verify guard::$msg"
	fi
	if [ -n "${GITHUB_OUTPUT:-}" ]; then
		{
			echo "covered=$covered"
			echo "reason=$reason"
		} >>"$GITHUB_OUTPUT"
	fi
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
		echo "OverSire verify guard, job $job: covered=$covered ($reason)" >>"$GITHUB_STEP_SUMMARY"
	fi
	echo "OverSire verify guard: covered=$covered ($reason)"
	exit 0
}

# api writes the answer of a GET to $tmp/out.
api() { gh api "$1" >"$tmp/out" 2>"$tmp/err"; }
apierr() {
	reason="API error: $(head -n1 "$tmp/err")"
	finish
}

if [ -z "$job" ] || [ -z "$repo" ]; then
	reason="no job or no GITHUB_REPOSITORY"
	finish
fi
logins="$(printf '%s' "${INPUT_LOGINS:-}" | tr '[:upper:]' '[:lower:]' | tr -d ' ')"
if [ -z "${logins//,/}" ]; then
	reason="no allowed logins"
	finish
fi

sha="${INPUT_SHA:-}"
[ -n "$sha" ] || sha="${GUARD_PR_HEAD:-}"
[ -n "$sha" ] || sha="${GITHUB_SHA:-}"
case "${GUARD_EVENT:-}" in
pull_request | pull_request_target)
	if [ -n "${GUARD_PR_BASE:-}" ] && [ -n "${GUARD_PR_HEAD:-}" ]; then
		api "repos/$repo/compare/$GUARD_PR_BASE...$GUARD_PR_HEAD" || apierr
		behind="$(jq -r '.behind_by' "$tmp/out")" || apierr
		if [ "$behind" != 0 ]; then
			reason="the PR is behind its base"
			finish
		fi
	fi
	;;
esac

# local_status sets covered when an allowed login posted oversire/verify/<job> as success.
local_status() {
	api "repos/$repo/commits/$sha/statuses?per_page=100" || apierr
	found="$(jq -r --arg ctx "oversire/verify/$job" --arg logins "$logins" '
		($logins | split(",") | map(select(length > 0))) as $ok
		| [.[] | select(.context == $ctx and .state == "success" and ((.creator.login // "" | ascii_downcase) as $l | $ok | index($l)))]
		| if length > 0 then "ok:" + (.[0].description // "") else "" end' "$tmp/out")" || apierr
	if [ -n "$found" ]; then
		covered=true
		reason="local pass: ${found#ok:}"
		finish
	fi
}

# this_job_name gives the name of the running job, from the runner name. The fallback is the input job.
this_job_name() {
	if [ -n "${GITHUB_RUN_ID:-}" ] && [ -n "${RUNNER_NAME:-}" ] &&
		api "repos/$repo/actions/runs/$GITHUB_RUN_ID/attempts/${GITHUB_RUN_ATTEMPT:-1}/jobs?per_page=100"; then
		name="$(jq -r --arg r "$RUNNER_NAME" '[.jobs[] | select(.runner_name == $r and .status == "in_progress")][0].name // empty' "$tmp/out")"
		if [ -n "$name" ]; then
			printf '%s' "$name"
			return
		fi
	fi
	printf '%s' "$job"
}

# ci_pass sets covered when an earlier successful run of this workflow, on the same tree, ran this job (not as a skip of the guard).
ci_pass() {
	file="${GUARD_WORKFLOW_REF:-}"
	file="${file%%@*}"
	file="${file##*/}"
	[ -n "$file" ] || return 0
	api "repos/$repo/commits/$sha" || apierr
	tree="$(jq -r '.commit.tree.sha // empty' "$tmp/out")" || apierr
	[ -n "$tree" ] || return 0
	name="$(this_job_name)"
	api "repos/$repo/actions/workflows/$file/runs?status=success&per_page=20" || apierr
	runs="$(jq -r --arg tree "$tree" --arg self "${GITHUB_RUN_ID:-}" '
		(now - 14 * 86400 | strftime("%Y-%m-%dT%H:%M:%SZ")) as $since
		| .workflow_runs[] | select(.head_commit.tree_id == $tree and (.id | tostring) != $self and .created_at >= $since) | .id' "$tmp/out")" || apierr
	for run in $runs; do
		api "repos/$repo/actions/runs/$run/jobs?per_page=100" || apierr
		ids="$(jq -r --arg n "$name" '.jobs[] | select(.name == $n and .conclusion == "success") | .id' "$tmp/out")" || apierr
		for id in $ids; do
			api "repos/$repo/check-runs/$id/annotations" || apierr
			if ! jq -e 'any(.[]; .title == "OverSire verify guard")' "$tmp/out" >/dev/null; then
				covered=true
				reason="CI pass in run $run"
				finish
			fi
		done
	done
}

timeout="${INPUT_TIMEOUT:-60}"
case "$timeout" in '' | *[!0-9]*) timeout=60 ;; esac
poll="${GUARD_POLL:-5}"
local_status
ci_pass
# SECONDS counts whole seconds: add 1 so the wait is never shorter than the timeout.
end=$((SECONDS + timeout + 1))
while [ "$SECONDS" -lt "$end" ]; do
	sleep "$poll"
	local_status
done
reason="no pass for this tree"
finish
