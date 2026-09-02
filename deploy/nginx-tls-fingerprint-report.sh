#!/bin/sh

set -eu

capture_timezone="${CAPTURE_TIMEZONE:-Asia/Shanghai}"
current_day="$(TZ="$capture_timezone" date +%F)"
capture_file="${1:-/var/log/nginx-tls-fingerprint/captures-${current_day}.tsv}"
if [ ! -r "$capture_file" ] && [ "$#" -eq 0 ]; then
  # 兼容按日批次上线前的单文件采集记录。
  capture_file="/var/log/nginx-tls-fingerprint/captures.tsv"
fi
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
