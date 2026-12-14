#!/bin/sh
# Checks the shape of plugin/hooks/hooks.json, which `claude plugin validate` does not: a
# SessionStart key outside the "hooks" wrapper passes validation and is then silently dropped,
# so the hook never runs. docs/design.md, "The hook", is the contract:
#   1. "modules" lists ./register.ts, and the SessionStart hook sits under the top-level "hooks"
#      key next to it; nothing else is at the top level.
#   2. One SessionStart entry, matcher startup|resume|clear|fork, holding one command hook:
#      sh "${CLAUDE_PLUGIN_ROOT}/launch.sh", timeout 30.
# It then feeds the same check forms it must refuse, the wrapper-less one first, so a check
# that passes everything fails here. Needs jq.
#
# Usage: scripts/test-manifest.sh [hooks.json]   (exits non-zero when a check fails; the file
#        defaults to plugin/hooks/hooks.json)

set -u

here=$(cd "$(dirname "$0")" && pwd)
manifest=${1:-$here/../plugin/hooks/hooks.json}
command -v jq >/dev/null 2>&1 || {
	echo "test-manifest.sh: jq is not installed" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/souffleur-manifest.XXXXXX") || exit 1
trap 'rm -rf "$work"' EXIT

checks=0
fails=0

# expect <description> <command...>
expect() {
	what=$1
	shift
	checks=$((checks + 1))
	if "$@"; then
		printf 'ok    %s\n' "$what"
	else
		printf 'FAIL  %s\n' "$what"
		fails=$((fails + 1))
	fi
}

# The command is compared as text: ${CLAUDE_PLUGIN_ROOT} is for Claude Code to expand.
# shellcheck disable=SC2016
filter='
	(keys == ["hooks", "modules"])
	and (.modules | type == "array" and index("./register.ts") != null)
	and (.hooks | type == "object" and keys == ["SessionStart"])
	and (.hooks.SessionStart | type == "array" and length == 1)
	and (.hooks.SessionStart[0] | keys == ["hooks", "matcher"])
	and .hooks.SessionStart[0].matcher == "startup|resume|clear|fork"
	and (.hooks.SessionStart[0].hooks | type == "array" and length == 1)
	and .hooks.SessionStart[0].hooks[0] == {
		"type": "command",
		"command": "sh \"${CLAUDE_PLUGIN_ROOT}/launch.sh\"",
		"timeout": 30
	}
'

# shaped <file>: the file holds one JSON object of the shape above.
shaped() { [ "$(jq -e "$filter" "$1" 2>/dev/null)" = true ]; }
not_shaped() { ! shaped "$1"; }

# refused <description> <jq program that turns the good manifest into a bad one>
refused() {
	if jq "$2" "$manifest" >"$work/bad.json" 2>/dev/null; then
		expect "refuses $1" not_shaped "$work/bad.json"
	else
		expect "builds the form to refuse: $1" false
	fi
}

echo "# $manifest"
expect "is shaped as design.md says" shaped "$manifest"

echo "# forms the check must refuse"
# The form that passes `claude plugin validate` and is dropped: SessionStart beside "modules".
refused "SessionStart outside the hooks wrapper" '{modules, SessionStart: .hooks.SessionStart}'
refused "SessionStart both inside and outside the wrapper" '. + {SessionStart: .hooks.SessionStart}'
refused "no modules" 'del(.modules)'
refused "modules without register.ts" '.modules = ["./other.ts"]'
refused "a matcher without fork" '.hooks.SessionStart[0].matcher = "startup|resume|clear"'
refused "a matcher with compact" '.hooks.SessionStart[0].matcher = "startup|resume|clear|fork|compact"'
# shellcheck disable=SC2016
refused "launch.sh run without sh" '.hooks.SessionStart[0].hooks[0].command = "\"${CLAUDE_PLUGIN_ROOT}/launch.sh\""'
refused "another timeout" '.hooks.SessionStart[0].hooks[0].timeout = 60'
refused "no timeout" 'del(.hooks.SessionStart[0].hooks[0].timeout)'
refused "an async hook" '.hooks.SessionStart[0].hooks[0].async = true'
refused "a second SessionStart entry" '.hooks.SessionStart += .hooks.SessionStart'
printf '{' >"$work/broken.json"
expect "refuses a file that is not JSON" not_shaped "$work/broken.json"

echo
echo "$((checks - fails)) of $checks checks passed"
[ "$fails" -eq 0 ]
