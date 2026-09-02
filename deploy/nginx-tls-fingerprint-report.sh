#!/bin/sh

set -eu

capture_file="${1:-/var/log/nginx-tls-fingerprint/captures.tsv}"
if [ ! -r "$capture_file" ]; then
  echo "capture file is not readable: $capture_file" >&2
  exit 2
fi

printf 'count\tja3\tja4\tfirst_seen_epoch\tlast_seen_epoch\n'

# 报告只按 JA3/JA4 聚合，不输出可与客户关联的连接级明细。
awk -F '\t' '
  $1 == "frame.time_epoch" || $1 == "\"frame.time_epoch\"" { next }
  NF < 5 { next }
  {
    for (i = 1; i <= 5; i++) {
      sub(/^"/, "", $i)
      sub(/"$/, "", $i)
    }
    if ($3 == "" || $5 == "") { next }
    key = $3 SUBSEP $5
    count[key]++
    if (!(key in first) || $1 < first[key]) { first[key] = $1 }
    if (!(key in last) || $1 > last[key]) { last[key] = $1 }
    ja3[key] = $3
    ja4[key] = $5
  }
  END {
    for (key in count) {
      printf "%d\t%s\t%s\t%s\t%s\n", count[key], ja3[key], ja4[key], first[key], last[key]
    }
  }
' "$capture_file" | sort -t "$(printf '\t')" -k1,1nr
