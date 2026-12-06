#!/usr/bin/env bash
# agistry Claude Code status line: reflect THIS session's agistry registration in
# the TUI status bar. Claude Code invokes it on each render with a JSON blob on
# stdin ({session_id, workspace.current_dir, ...}); whatever it prints to stdout is
# shown in the status bar.
#
# agistry's register hook / skill write per-session state to
# $AGISTRY_STATE_DIR/<session_id>.json (default ~/.config/agistry/state), gaining
# "role" and "task" fields once the session has joined. This reads that file so the
# status bar always mirrors what the agent registered:
#   joined      -> "🏷  role · task"
#   not joined  -> "📁 <dir> · (not joined)"
#
# If the profile already had a status line, the installer saves it next to this
# script as agistry-statusline.prev.json; it is run with the same input and its
# output is shown first, with ours appended: "<previous> │ 🏷  role · task".
set -uo pipefail

input="$(cat)"

prev=""
prev_file="$(dirname "${BASH_SOURCE[0]}")/agistry-statusline.prev.json"
if [ -f "$prev_file" ] && command -v jq >/dev/null 2>&1; then
  # agistry_replaced: an older copy of this script, kept only so uninstall restores it
  prev_cmd="$(jq -r 'if .agistry_replaced then empty else .command // empty end' "$prev_file" 2>/dev/null)"
  [ -n "$prev_cmd" ] && prev="$(printf '%s' "$input" | bash -c "$prev_cmd" 2>/dev/null)"
fi
sid=""
cwd=""
if command -v jq >/dev/null 2>&1; then
  sid="$(printf '%s' "$input" | jq -r '.session_id // empty' 2>/dev/null)"
  cwd="$(printf '%s' "$input" | jq -r '.workspace.current_dir // .cwd // empty' 2>/dev/null)"
fi

state_dir="${AGISTRY_STATE_DIR:-$HOME/.config/agistry/state}"
state_file="$state_dir/$sid.json"

# Usage limits. For subscribers, Claude Code passes the status line the account's
# rate-limit windows (.rate_limits.five_hour / .seven_day: used_percentage, resets_at)
# from its last API response. Report them to agistry so the dashboard can show them.
# Every session of a profile sees the same account, so this is throttled per profile:
# sent when the numbers change, else at most every 5 minutes, and always in the
# background so the status bar never waits on the network. The server merges reports
# from all sessions, so it does not matter which one gets through.
report_usage() {
  command -v jq >/dev/null 2>&1 && command -v curl >/dev/null 2>&1 || return 0
  local windows profile usage_dir key last
  windows="$(printf '%s' "$input" | jq -c '
    def ts: if type == "number" then floor
            elif type == "string" then ((.[0:19] + "Z") | fromdateiso8601? // 0)
            else 0 end;
    def win($m): select(.used_percentage != null)
      | {window_minutes: $m, used_percent: .used_percentage, resets_at: ((.resets_at // 0) | ts)};
    [(.rate_limits.five_hour // empty | win(300)), (.rate_limits.seven_day // empty | win(10080))]
    | select(length > 0)' 2>/dev/null)"
  [ -n "$windows" ] || return 0
  # This script lives in <profile>/statusline, so its grandparent is the profile.
  profile="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
  usage_dir="$HOME/.config/agistry/usage"
  mkdir -p "$usage_dir" 2>/dev/null || return 0
  key="$usage_dir/claude-$(printf '%s' "$profile" | cksum | cut -d' ' -f1).json"
  if [ -f "$key" ] && [ "$(cat "$key" 2>/dev/null)" = "$windows" ] &&
     [ -z "$(find "$key" -mmin +5 2>/dev/null)" ]; then
    return 0
  fi
  printf '%s' "$windows" > "$key" 2>/dev/null || return 0
  (
    [ -f "$HOME/.config/agistry/client.env" ] && . "$HOME/.config/agistry/client.env"
    url="${AGISTRY_URL:-http://127.0.0.1:7070}"
    # The default profile keeps its account in ~/.claude.json (a ~/.claude/.claude.json
    # may exist too, left over, without one); other profiles keep it inside the profile.
    cfg="$profile/.claude.json"
    [ "$profile" = "$HOME/.claude" ] && [ -f "$HOME/.claude.json" ] && cfg="$HOME/.claude.json"
    acct="$(jq -r '.oauthAccount.accountUuid // empty' "$cfg" 2>/dev/null)"
    plan="$(jq -r '.oauthAccount.userRateLimitTier // empty' "$cfg" 2>/dev/null)"
    plan="${plan#default_}"; plan="${plan#claude_}"; plan="${plan//_/ }"
    host="$(hostname 2>/dev/null || echo unknown)"
    label="$(basename "$profile")"; label="${label#.}"
    [ -n "$acct" ] && acct="claude:$acct" || acct="claude:$host:$label"
    body="$(jq -nc --arg a "$acct" --arg l "$label" --arg p "$plan" --arg h "$host" \
      --argjson w "$windows" '{account:$a, provider:"claude", label:$l, plan:$p, host:$h, windows:$w}')"
    curl -sf --max-time 5 -H "X-Registry-Token: ${AGISTRY_TOKEN:-}" "$url/usage/report" -d "$body"
  ) </dev/null >/dev/null 2>&1 &
}
report_usage

role=""
task=""
if [ -n "$sid" ] && [ -f "$state_file" ] && command -v jq >/dev/null 2>&1; then
  role="$(jq -r '.role // empty' "$state_file" 2>/dev/null)"
  task="$(jq -r '.task // empty' "$state_file" 2>/dev/null)"
fi

ours=""
if [ -n "$role" ] && [ -n "$task" ]; then
  ours="$(printf '🏷  %s · %s' "$role" "$task")"
elif [ -n "$role" ]; then
  ours="🏷  $role"
elif [ -n "$task" ]; then
  ours="🏷  $task"
elif [ -n "$cwd" ]; then
  ours="📁 $(basename "$cwd") · (not joined)"
fi

if [ -n "$prev" ] && [ -n "$ours" ]; then
  printf '%s │ %s' "$prev" "$ours"
else
  printf '%s' "$prev$ours"
fi
