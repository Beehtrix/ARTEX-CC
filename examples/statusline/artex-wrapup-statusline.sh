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
#   ARTEX_WRAPUP_SOFT, ARTEX_WRAPUP_HARD, ARTEX_WRAPUP_WEEKLY_SOFT, ARTEX_WRAPUP
#                            read by artex-cc wrapup signal, as documented
#
# Without ARTEX_PG and ARTEX_STATUSLINE_DATA it only prints the status line.
# It signals a window for a directory only when that window's
# used_percentage or resets_at, the directory or the DSN (kept as a hash)
# changed since the last signal that succeeded there. Signals run in the
# background so the status line never waits on the database, and a failed
# or canceled run is retried on the next update.

set -u

if ! command -v jq >/dev/null 2>&1; then
	printf '%s\n' "[artex statusline: install jq]"
	exit 0
fi

input=$(cat)
state_dir="${XDG_STATE_HOME:-$HOME/.local/state}/artex-wrapup-statusline"
artex="${ARTEX_CC_BIN:-artex-cc}"
data_dirs="${ARTEX_STATUSLINE_DATA:-}"

IFS=$'\x1f' read -r model dir five_pct five_resets week_pct week_resets spend_pct spend_resets < <(
	jq -r '[
		.model.display_name // "",
		.workspace.current_dir // "",
		.rate_limits.five_hour.used_percentage // "",
		.rate_limits.five_hour.resets_at // "",
		.rate_limits.seven_day.used_percentage // "",
		.rate_limits.seven_day.resets_at // "",
		.rate_limits.spend_limit.used_percentage // "",
		.rate_limits.spend_limit.resets_at // ""
	] | map(tostring | gsub("[\\n\\r\u001f]"; " ")) | join("\u001f")' <<<"$input" 2>/dev/null
)

hash() {
	if command -v sha256sum >/dev/null 2>&1; then
		printf '%s' "$1" | sha256sum | cut -d' ' -f1
	elif command -v shasum >/dev/null 2>&1; then
		printf '%s' "$1" | shasum -a 256 | cut -d' ' -f1
	else
		printf '%s' "$1" | cksum | cut -d' ' -f1
	fi
}

wrapup_off() {
	case "${ARTEX_WRAPUP:-}" in
	[Oo][Ff][Ff] | 0 | [Ff] | [Ff][Aa][Ll][Ss][Ee]) return 0 ;;
	esac
	return 1
}

feed() {
	local window=$1 pct=$2 resets=$3 pg_hash d dirs args key file pending=()
	[ -n "$pct" ] && [ -n "${ARTEX_PG:-}" ] && [ -n "$data_dirs" ] || return 0
	wrapup_off && return 0
	pg_hash=$(hash "$ARTEX_PG")
	IFS=: read -ra dirs <<<"$data_dirs"
	for d in "${dirs[@]}"; do
		[ -n "$d" ] || continue
		key="$pct $resets $pg_hash $d"
		file="$state_dir/$window.$(hash "$d")"
		[ "$(cat "$file" 2>/dev/null)" = "$key" ] || pending+=("$d")
	done
	[ "${#pending[@]}" -gt 0 ] || return 0
	mkdir -p "$state_dir" || return 0
	args=(--window "$window" --used-percentage "$pct" --source statusline)
	[ -n "$resets" ] && args+=(--resets-at "$resets")
	(
		if command -v flock >/dev/null 2>&1; then
			exec 9>"$state_dir/$window.lock" || exit 0
			flock -n 9 || exit 0
		fi
		for d in "${pending[@]}"; do
			"$artex" wrapup signal --data "$d" "${args[@]}" || continue
			key="$pct $resets $pg_hash $d"
			file="$state_dir/$window.$(hash "$d")"
			printf '%s\n' "$key" >"$file.tmp.$$" && mv -f "$file.tmp.$$" "$file"
		done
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
