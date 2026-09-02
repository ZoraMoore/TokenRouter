#!/bin/sh

set -eu

# 旁路采集只读取 TLS ClientHello，不保存 IP、HTTP 头、请求体或原始数据包。
# CAPTURE_SNI 只允许普通 DNS 主机名，避免环境变量被拼入 Wireshark 过滤表达式。
capture_sni="${CAPTURE_SNI:-api.scienceedu.me}"
capture_limit="${CAPTURE_LIMIT:-10000}"
capture_batch_seconds="${CAPTURE_BATCH_SECONDS:-120}"
capture_timezone="${CAPTURE_TIMEZONE:-Asia/Shanghai}"
log_directory="${LOGS_DIRECTORY:-/var/log/nginx-tls-fingerprint}"
runtime_directory="${RUNTIME_DIRECTORY:-/run/nginx-tls-fingerprint}"
case "$capture_sni" in
  ''|*[!A-Za-z0-9.-]*)
    echo "CAPTURE_SNI must be a DNS hostname" >&2
    exit 2
    ;;
esac

for numeric_value in "$capture_limit" "$capture_batch_seconds"; do
  case "$numeric_value" in
    ''|*[!0-9]*|0)
      echo "CAPTURE_LIMIT and CAPTURE_BATCH_SECONDS must be positive integers" >&2
      exit 2
      ;;
  esac
done
capture_limit="$(expr "$capture_limit" + 0)"
capture_batch_seconds="$(expr "$capture_batch_seconds" + 0)"

case "$log_directory" in
  /var/log/nginx-tls-fingerprint|/var/log/private/nginx-tls-fingerprint) ;;
  *)
    echo "LOGS_DIRECTORY must be the dedicated TLS fingerprint log directory" >&2
    exit 2
    ;;
esac

day_key="$(TZ="$capture_timezone" date +%F)"
log_file="${log_directory}/captures-${day_key}.tsv"
batch_file="${runtime_directory}/capture-batch.tsv"
next_midnight_epoch="$(TZ="$capture_timezone" date -d 'tomorrow 00:00:00' +%s)"
# 提前五秒结束当天进程，确保次日 00:00 的 timer 不会撞上仍为 active 的旧单元。
stop_epoch=$((next_midnight_epoch - 5))

display_filter="tls.handshake.type == 1 && tls.handshake.extensions_server_name == \"${capture_sni}\""

header='frame.time_epoch\ttls.handshake.extensions_server_name\ttls.handshake.ja3\ttls.handshake.ja3_full\ttls.handshake.ja4\ttls.handshake.ja4_r\ttls.handshake.ciphersuite\ttls.handshake.extension.type\ttls.handshake.extensions_supported_group\ttls.handshake.sig_hash_alg\ttls.handshake.extensions_alpn_str\ttls.handshake.extensions.supported_version\ttls.handshake.extensions_key_share_group\ttls.extension.psk_ke_mode\ttls.handshake.extensions_ec_point_format'
if [ ! -s "$log_file" ]; then
  printf '%b\n' "$header" >"$log_file"
fi

captured_total="$(awk -F '\t' '$1 != "frame.time_epoch" && $1 != "\"frame.time_epoch\"" && NF >= 5 { count++ } END { print count + 0 }' "$log_file")"

# 每日启动时清理超过留存期的日文件；匹配范围固定在专用目录和严格日期文件名。
find "$log_directory" -maxdepth 1 -type f -name 'captures-????-??-??.tsv' -mtime +14 -delete

terminate_requested=0
child_pid=''
handle_termination() {
  terminate_requested=1
  if [ -n "$child_pid" ]; then
    kill "$child_pid" 2>/dev/null || true
  fi
}
trap handle_termination INT TERM HUP

echo "TLS fingerprint daily capture started: day=${day_key} existing=${captured_total} limit=${capture_limit}"

while [ "$captured_total" -lt "$capture_limit" ]; do
  now_epoch="$(date +%s)"
  remaining_seconds=$((stop_epoch - now_epoch))
  if [ "$remaining_seconds" -le 0 ]; then
    echo "TLS fingerprint daily capture stopped at day boundary: captured=${captured_total}"
    exit 0
  fi

  batch_seconds="$capture_batch_seconds"
  if [ "$batch_seconds" -gt "$remaining_seconds" ]; then
    batch_seconds="$remaining_seconds"
  fi
  : >"$batch_file"

  # 禁用应用数据重组和 TCP 状态分析，避免长连接与请求体让 TShark 内存持续增长。
  # 两分钟微批进一步限制单个解析进程的生命周期和会话状态规模。
  /usr/bin/tshark \
    -l \
    -n \
    -i any \
    -a "duration:${batch_seconds}" \
    -B 64 \
    -o tcp.desegment_tcp_streams:FALSE \
    -o tcp.analyze_sequence_numbers:FALSE \
    -o tcp.relative_sequence_numbers:FALSE \
    -o tcp.track_bytes_in_flight:FALSE \
    -o tls.desegment_ssl_records:FALSE \
    -o tls.desegment_ssl_application_data:FALSE \
    -f 'tcp dst port 443' \
    -Y "$display_filter" \
    -T fields \
    -E header=n \
    -E separator=/t \
    -E quote=d \
    -E escape=y \
    -E occurrence=a \
    -E aggregator=, \
    -e frame.time_epoch \
    -e tls.handshake.extensions_server_name \
    -e tls.handshake.ja3 \
    -e tls.handshake.ja3_full \
    -e tls.handshake.ja4 \
    -e tls.handshake.ja4_r \
    -e tls.handshake.ciphersuite \
    -e tls.handshake.extension.type \
    -e tls.handshake.extensions_supported_group \
    -e tls.handshake.sig_hash_alg \
    -e tls.handshake.extensions_alpn_str \
    -e tls.handshake.extensions.supported_version \
    -e tls.handshake.extensions_key_share_group \
    -e tls.extension.psk_ke_mode \
    -e tls.handshake.extensions_ec_point_format \
    >"$batch_file" &
  child_pid=$!

  child_status=0
  wait "$child_pid" || child_status=$?
  child_pid=''
  if [ "$terminate_requested" -eq 1 ]; then
    exit 0
  fi
  if [ "$child_status" -ne 0 ]; then
    echo "TShark capture batch failed with status ${child_status}" >&2
    exit "$child_status"
  fi

  remaining_records=$((capture_limit - captured_total))
  # 只把当日剩余额度内的记录追加到日文件，并单独写出本批计数。
  awk -F '\t' -v max="$remaining_records" -v output="$log_file" -v count_file="${runtime_directory}/appended-count" '
    NF >= 5 && written < max { print >> output; written++ }
    END { print written + 0 > count_file }
  ' "$batch_file"
  appended_count="$(cat "${runtime_directory}/appended-count")"
  captured_total=$((captured_total + appended_count))
done

echo "TLS fingerprint daily capture reached limit: captured=${captured_total} limit=${capture_limit}"
