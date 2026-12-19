#!/bin/sh
# Aggregate the anonymous pings `aswap telemetry on` sends to
# aswap.bill.web.id/ping. One log line per event is the whole record:
#   2026-12-19T10:00:00+00:00 id=… v=v0.13.0 os=darwin arch=arm64 event=run remote=…
#
# Run it on the VM (optionally from the last N days):
#   ssh ubuntu@43.173.30.105 'sh -s' < scripts/ping-stats.sh          # all time
#   ssh ubuntu@43.173.30.105 'sh -s' < scripts/ping-stats.sh -- 7     # last 7 days
set -eu
log=/var/log/nginx/aswap-ping.log
days="${1:-all}"
[ "$days" = "--" ] && days="${2:-all}"
since=""
case "$days" in
  all) ;;
  ''|*[!0-9]*) echo "usage: sh -s < ping-stats.sh [-- days | all]" >&2; exit 2 ;;
  *) since=$(date -u -d "$days days ago" +%Y-%m-%d) ;;
esac
[ -s "$log" ] || { echo "no pings yet in $log"; exit 0; }

awk -v since="$since" '
substr($1, 1, 10) < since { next }
{
  id = $2;    sub(/^id=/, "", id)
  v = $3;     sub(/^v=/, "", v)
  os = $4;    sub(/^os=/, "", os)
  arch = $5;  sub(/^arch=/, "", arch)
  event = $6; sub(/^event=/, "", event)
  day = substr($1, 1, 10)
  pings[day]++
  uid[day "|" id] = 1
  byver[v]++
  byplat[os "-" arch]++
  byevent[event]++
  if (!(id in seen)) { seen[id] = 1; installs++ }
}
END {
  for (k in uid) { n = index(k, "|"); uniq[substr(k, 1, n - 1)]++ }
  printf "installs seen: %d%s\n", installs, (since ? " (since " since ")" : " (all time)")
  print ""
  print "day        pings  unique ids"
  for (d in pings) printf "%s  %5d  %3d\n", d, pings[d], uniq[d] + 0
  print ""
  print "versions:"
  for (v in byver) printf "  %-10s %d\n", v, byver[v]
  print ""
  print "platforms:"
  for (p in byplat) printf "  %-22s %d\n", p, byplat[p]
  print ""
  print "events:"
  for (e in byevent) printf "  %-10s %d\n", e, byevent[e]
}
' "$log"
