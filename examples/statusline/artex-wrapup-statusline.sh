#!/usr/bin/env bash
# Example Claude Code status line that feeds ARTEX wrap-up from the
# rate_limits object Claude Code passes on stdin, then prints a normal
# status line. Requires jq and artex-cc on PATH.
#
# Install: copy to ~/.claude/artex-wrapup-statusline.sh, chmod +x, and set
# in ~/.claude/settings.json:
#
#   "statusLine": {"type": "command", "command": "~/.claude/artex-wrapup-statusline.sh"}
#
# Environment (Claude Code passes its own environment to the command):
#   ARTEX_PG                 PostgreSQL DSN the engagement's serve uses
#   ARTEX_STATUSLINE_DATA    engagement data directory (where .artex.json is);
#                            several directories separated by ':' feed each one
#   ARTEX_CC_BIN             artex-cc binary (default: artex-cc)
#
# Without ARTEX_PG and ARTEX_STATUSLINE_DATA it only prints the status line.
# It signals a window only when its used_percentage or resets_at changes,
# remembering what it last sent in one small file per window. The signal
# runs in the background so the status line never waits on the database;
# the file is written only after every signal succeeded, so a failed or
# cancelled run is retried on the next update.

set -u

input=$(cat)
state_dir="${XDG_STATE_HOME:-$HOME/.local/state}/artex-wrapup-statusline"
artex="${ARTEX_CC_BIN:-artex-cc}"
data_dirs="${ARTEX_STATUSLINE_DATA:-}"

IFS=$'\x1f' read -r model dir five_pct five_resets week_pct week_resets spend_pct spend_resets < <(
	jq -r '[
		.model.display_name // "",
		.workspace.current_dir // "",
		(.rate_limits.five_hour.used_percentage // "" | tostring),
		(.rate_limits.five_hour.resets_at // "" | tostring),
		(.rate_limits.seven_day.used_percentage // "" | tostring),
		(.rate_limits.seven_day.resets_at // "" | tostring),
		(.rate_limits.spend_limit.used_percentage // "" | tostring),
		(.rate_limits.spend_limit.resets_at // "" | tostring)
	] | join("\u001f")' <<<"$input" 2>/dev/null
)

feed() {
	local window=$1 pct=$2 resets=$3 key file d dirs args
	[ -n "$pct" ] && [ -n "${ARTEX_PG:-}" ] && [ -n "$data_dirs" ] || return 0
	key="$pct $resets $data_dirs"
	file="$state_dir/$window"
	[ "$(cat "$file" 2>/dev/null)" = "$key" ] && return 0
	mkdir -p "$state_dir" || return 0
	IFS=: read -ra dirs <<<"$data_dirs"
	args=(--window "$window" --used-percentage "$pct" --source statusline)
	[ -n "$resets" ] && args+=(--resets-at "$resets")
	(
		for d in "${dirs[@]}"; do
			"$artex" wrapup signal --data "$d" "${args[@]}" || exit 1
		done
		printf '%s\n' "$key" >"$file"
	) </dev/null >/dev/null 2>&1 &
}

feed five_hour "$five_pct" "$five_resets"
feed seven_day "$week_pct" "$week_resets"
feed spend "$spend_pct" "$spend_resets"

line="[${model:-Claude}] ${dir##*/}"
[ -n "$five_pct" ] && line+=" | 5h ${five_pct%.*}%"
[ -n "$week_pct" ] && line+=" | 7d ${week_pct%.*}%"
[ -n "$spend_pct" ] && line+=" | spend ${spend_pct%.*}%"
printf '%s\n' "$line"
