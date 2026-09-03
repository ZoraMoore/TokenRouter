#!/bin/sh

set -eu

# 旁路采集只保存匿名化后的 TLS ClientHello 结构，不保存 IP、端口、HTTP 头、
# 请求体、密钥材料、ticket、随机数或原始数据包。
# CAPTURE_SNI 只允许普通 DNS 主机名，避免环境变量被拼入 Wireshark 过滤表达式。
capture_sni="${CAPTURE_SNI:-api.scienceedu.me}"
capture_limit="${CAPTURE_LIMIT:-10000}"
capture_batch_seconds="${CAPTURE_BATCH_SECONDS:-120}"
capture_timezone="${CAPTURE_TIMEZONE:-Asia/Shanghai}"
capture_filter_mode="${CAPTURE_FILTER_MODE:-auto}"
capture_snaplen="${CAPTURE_SNAPLEN:-16384}"
capture_validate_only="${CAPTURE_VALIDATE_ONLY:-0}"
log_directory="${LOGS_DIRECTORY:-/var/log/nginx-tls-fingerprint}"
runtime_directory="${RUNTIME_DIRECTORY:-/run/nginx-tls-fingerprint}"

case "$capture_sni" in
  ''|*[!A-Za-z0-9.-]*)
    echo "CAPTURE_SNI must be a DNS hostname" >&2
    exit 2
    ;;
esac

for numeric_value in "$capture_limit" "$capture_batch_seconds" "$capture_snaplen"; do
  case "$numeric_value" in
    ''|*[!0-9]*|0)
      echo "CAPTURE_LIMIT, CAPTURE_BATCH_SECONDS and CAPTURE_SNAPLEN must be positive integers" >&2
      exit 2
      ;;
  esac
done
capture_limit="$(expr "$capture_limit" + 0)"
capture_batch_seconds="$(expr "$capture_batch_seconds" + 0)"
capture_snaplen="$(expr "$capture_snaplen" + 0)"
if [ "$capture_snaplen" -lt 2048 ] || [ "$capture_snaplen" -gt 65535 ]; then
  echo "CAPTURE_SNAPLEN must be between 2048 and 65535 bytes" >&2
  exit 2
fi

case "$capture_filter_mode" in
  auto|strict|port) ;;
  *)
    echo "CAPTURE_FILTER_MODE must be auto, strict or port" >&2
    exit 2
    ;;
esac
case "$capture_validate_only" in
  0|1) ;;
  *)
    echo "CAPTURE_VALIDATE_ONLY must be 0 or 1" >&2
    exit 2
    ;;
esac

case "$log_directory" in
  /var/log/nginx-tls-fingerprint|/var/log/private/nginx-tls-fingerprint) ;;
  *)
    echo "LOGS_DIRECTORY must be the dedicated TLS fingerprint log directory" >&2
    exit 2
    ;;
esac

if [ ! -d "$runtime_directory" ] || [ ! -w "$runtime_directory" ]; then
  echo "RUNTIME_DIRECTORY must exist and be writable" >&2
  exit 2
fi

# 启动时缓存字段目录。核心字段缺失时安全失败；扩展观测字段缺失时保留一个
# 自描述的降级 schema，并由报告明确显示 unavailable。
field_catalog="${runtime_directory}/tshark-fields"
field_catalog_tmp="${field_catalog}.tmp.$$"
if ! /usr/bin/tshark -G fields 2>/dev/null | awk -F '\t' '$3 != "" { print $3 }' >"$field_catalog_tmp"; then
  rm -f "$field_catalog_tmp"
  echo "failed to read TShark field catalog" >&2
  exit 1
fi
mv -f "$field_catalog_tmp" "$field_catalog"

field_available() {
  grep -Fxq "$1" "$field_catalog"
}

for required_field in \
  frame.time_epoch \
  tls.handshake.type \
  tls.handshake.extensions_server_name \
  tls.handshake.ja3 \
  tls.handshake.ja4 \
  tls.handshake.ja4_r \
  tls.handshake.ciphersuite \
  tls.handshake.extension.type \
  tls.handshake.extension.len
do
  if ! field_available "$required_field"; then
    echo "TShark does not provide required field: $required_field" >&2
    exit 1
  fi
done

# BPF 对 IPv4 和无扩展头的 IPv6 分别解析 TCP 数据偏移，只把 TCP payload
# 以 TLS Handshake record / ClientHello 开始的包交给 TShark。分片或跨段的
# ClientHello 可能无法通过严格过滤，因此保留显式 port 兼容模式和自动回退。
strict_capture_filter='(ip and tcp dst port 443 and tcp[((tcp[12] & 0xf0) >> 2)] = 0x16 and tcp[((tcp[12] & 0xf0) >> 2) + 5] = 0x01) or (ip6 and tcp dst port 443 and ip6[40 + ((ip6[52] & 0xf0) >> 2)] = 0x16 and ip6[40 + ((ip6[52] & 0xf0) >> 2) + 5] = 0x01)'
port_capture_filter='tcp dst port 443'
selected_filter_mode=''
capture_filter=''

strict_filter_supported=0
filter_check_output="${runtime_directory}/capture-filter-check.out"
filter_check_error="${runtime_directory}/capture-filter-check.err"
if [ "$capture_filter_mode" != 'port' ] && [ -x /usr/bin/dumpcap ]; then
  # dumpcap 在部分权限错误下仍返回 0，必须同时确认它实际输出了 BPF 指令。
  if /usr/bin/dumpcap -i any -f "$strict_capture_filter" -d >"$filter_check_output" 2>"$filter_check_error" && grep -Eq '^\([0-9][0-9][0-9]\)' "$filter_check_output"; then
    strict_filter_supported=1
  fi
fi
rm -f "$filter_check_output" "$filter_check_error"

case "$capture_filter_mode" in
  strict)
    if [ "$strict_filter_supported" -ne 1 ]; then
      echo "strict IPv4/IPv6 ClientHello capture filter is not supported" >&2
      exit 1
    fi
    selected_filter_mode='strict_ipv4_ipv6_clienthello_start'
    capture_filter="$strict_capture_filter"
    ;;
  port)
    selected_filter_mode='tcp_port_compatibility'
    capture_filter="$port_capture_filter"
    ;;
  auto)
    if [ "$strict_filter_supported" -eq 1 ]; then
      selected_filter_mode='strict_ipv4_ipv6_clienthello_start'
      capture_filter="$strict_capture_filter"
    else
      selected_filter_mode='tcp_port_compatibility_fallback'
      capture_filter="$port_capture_filter"
      echo "strict ClientHello capture filter unavailable; falling back to tcp dst port 443" >&2
    fi
    ;;
esac

display_filter="tls.handshake.type == 1 && tls.handshake.extensions_server_name == \"${capture_sni}\""

# 输出字段名与 TShark 字段名使用冒号分隔；两侧均为代码内常量，不能由环境变量注入。
# 不采集 PSK identity、session ticket、ECH payload、key exchange bytes 或 padding bytes。
field_specs='ja3:tls.handshake.ja3
ja4:tls.handshake.ja4
ja3_full:tls.handshake.ja3_full
ja4_r:tls.handshake.ja4_r
frame_len:frame.len
frame_cap_len:frame.cap_len
record_version:tls.record.version
record_length:tls.record.length
handshake_version:tls.handshake.version
handshake_length:tls.handshake.length
session_id_length:tls.handshake.session_id_length
compression_method:tls.handshake.comp_method
compression_methods:tls.handshake.comp_methods
compression_methods_length:tls.handshake.comp_methods_length
extensions_length:tls.handshake.extensions_length
cipher_suites:tls.handshake.ciphersuite
extension_types:tls.handshake.extension.type
extension_lengths:tls.handshake.extension.len
supported_groups:tls.handshake.extensions_supported_group
supported_groups_length:tls.handshake.extensions_supported_groups_length
signature_algorithms:tls.handshake.sig_hash_alg
alpn:tls.handshake.extensions_alpn_str
alpn_extension_length:tls.handshake.extensions_alpn_len
supported_versions:tls.handshake.extensions.supported_version
supported_versions_length:tls.handshake.extensions.supported_versions_len
key_share_groups:tls.handshake.extensions_key_share_group
key_share_client_length:tls.handshake.extensions_key_share_client_length
key_share_exchange_lengths:tls.handshake.extensions_key_share_key_exchange_length
psk_modes:tls.extension.psk_ke_mode
psk_modes_length:tls.extension.psk_ke_modes_length
ec_point_formats:tls.handshake.extensions_ec_point_format
ec_point_formats_length:tls.handshake.extensions_ec_point_formats_length
status_request_types:tls.handshake.extensions_status_request_type
alps_extension_length:tls.handshake.extensions_alps_len'

selected_tshark_fields=''
selected_output_fields=''
missing_optional_fields=''
selected_field_count=1
raw_alpn_index=0
tab="$(printf '\t')"
header="schema_version${tab}observed_minute_epoch"
for field_spec in $field_specs; do
  output_field="${field_spec%%:*}"
  tshark_field="${field_spec#*:}"
  if field_available "$tshark_field"; then
    selected_tshark_fields="${selected_tshark_fields} ${tshark_field}"
    selected_output_fields="${selected_output_fields} ${output_field}"
    header="${header}${tab}${output_field}"
    selected_field_count=$((selected_field_count + 1))
    if [ "$output_field" = 'alpn' ]; then
      raw_alpn_index="$selected_field_count"
    fi
  else
    missing_optional_fields="${missing_optional_fields} ${output_field}"
  fi
done

# JA3 与 JA4 在固定字段列表的最前面；核心检查保证二者一定存在。
case "$selected_output_fields" in
  ' ja3 ja4 '*) ;;
  *)
    echo "internal field selection error: ja3/ja4 are not first" >&2
    exit 1
    ;;
esac
missing_optional_value="${missing_optional_fields# }"
if [ -z "$missing_optional_value" ]; then
  missing_optional_value='none'
fi

if [ "$capture_validate_only" -eq 1 ]; then
  echo "TLS fingerprint collector validation succeeded: filter=${selected_filter_mode} snaplen=${capture_snaplen} missing_optional=${missing_optional_value}"
  exit 0
fi

day_key="$(TZ="$capture_timezone" date +%F)"
log_file="${log_directory}/captures-${day_key}.v2.tsv"
metadata_file="${log_directory}/captures-${day_key}.v2.meta"
batch_file="${runtime_directory}/capture-batch.v2.tsv"
next_midnight_epoch="$(TZ="$capture_timezone" date -d 'tomorrow 00:00:00' +%s)"
# 提前五秒结束当天进程，确保次日 00:00 的 timer 不会撞上仍为 active 的旧单元。
stop_epoch=$((next_midnight_epoch - 5))

if [ ! -s "$log_file" ]; then
  printf '%s\n' "$header" >"$log_file"
else
  existing_header="$(sed -n '1p' "$log_file")"
  if [ "$existing_header" != "$header" ]; then
    echo "existing v2 capture schema does not match the current TShark field set" >&2
    exit 1
  fi
fi

v2_captured_total="$(awk -F '\t' '$1 == "2" || $1 == "\"2\"" { count++ } END { print count + 0 }' "$log_file")"
legacy_log_file="${log_directory}/captures-${day_key}.tsv"
legacy_captured_total=0
if [ -r "$legacy_log_file" ]; then
  legacy_captured_total="$(awk -F '\t' '$1 != "frame.time_epoch" && $1 != "\"frame.time_epoch\"" && NF >= 5 { count++ } END { print count + 0 }' "$legacy_log_file")"
fi
# 同一天从 v1 切换到 v2 时沿用已消耗额度，避免部署当天重复采集 10,000 条。
captured_total=$((v2_captured_total + legacy_captured_total))

# 元数据不含连接级时间或标识。live -T fields 模式不导出可靠的内核丢包计数，
# 因此必须写成 not_measured，不能把“未观察到错误”解释为零丢包。
metadata_tmp="${metadata_file}.tmp.$$"
{
  printf '%s\n' 'schema_version=2'
  printf '%s\n' 'collection_mode=anonymous_passive'
  printf '%s\n' 'promotion_eligible=false'
  printf '%s\n' 'packet_drop_status=not_measured'
  printf '%s\n' 'packet_drop_reason=tshark_live_fields_mode_has_no_reliable_kernel_drop_counter'
  printf '%s\n' "capture_filter_mode=${selected_filter_mode}"
  printf '%s\n' 'capture_filter_loss_risk=segmented_clienthello_ipv6_extension_headers_and_retransmission_bias'
  printf '%s\n' "capture_snaplen=${capture_snaplen}"
  printf '%s\n' 'timestamp_precision=minute'
  printf '%s\n' "missing_optional_fields=${missing_optional_value}"
} >"$metadata_tmp"
chmod 0640 "$metadata_tmp"
mv -f "$metadata_tmp" "$metadata_file"

# 每日启动时清理超过留存期的日文件；匹配范围固定在专用目录和严格日期文件名。
find "$log_directory" -maxdepth 1 -type f -name 'captures-????-??-??.tsv' -mtime +14 -delete
find "$log_directory" -maxdepth 1 -type f -name 'captures-????-??-??.v2.tsv' -mtime +14 -delete
find "$log_directory" -maxdepth 1 -type f -name 'captures-????-??-??.v2.meta' -mtime +14 -delete

terminate_requested=0
child_pid=''
cleanup_runtime_data() {
  if [ -n "${batch_file:-}" ] && [ -f "$batch_file" ]; then
    : >"$batch_file"
  fi
}
handle_termination() {
  terminate_requested=1
  if [ -n "$child_pid" ]; then
    kill "$child_pid" 2>/dev/null || true
  fi
}
trap cleanup_runtime_data EXIT
trap handle_termination INT TERM HUP

echo "TLS fingerprint daily capture started: day=${day_key} existing=${captured_total} limit=${capture_limit} format=v2 filter=${selected_filter_mode}"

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
  # 严格 capture filter、有限 snaplen 与两分钟微批共同约束包量、复制量和状态寿命。
  set -- /usr/bin/tshark \
    -l \
    -n \
    -p \
    -i any \
    -a "duration:${batch_seconds}" \
    -B 64 \
    -s "$capture_snaplen" \
    -o tcp.desegment_tcp_streams:FALSE \
    -o tcp.analyze_sequence_numbers:FALSE \
    -o tcp.relative_sequence_numbers:FALSE \
    -o tcp.track_bytes_in_flight:FALSE \
    -o tls.desegment_ssl_records:FALSE \
    -o tls.desegment_ssl_application_data:FALSE \
    -f "$capture_filter" \
    -Y "$display_filter" \
    -T fields \
    -E header=n \
    -E separator=/t \
    -E quote=d \
    -E escape=y \
    -E occurrence=a \
    -E aggregator=, \
    -e frame.time_epoch
  for tshark_field in $selected_tshark_fields; do
    set -- "$@" -e "$tshark_field"
  done
  "$@" >"$batch_file" &
  child_pid=$!

  child_status=0
  wait "$child_pid" || child_status=$?
  child_pid=''
  if [ "$terminate_requested" -eq 1 ]; then
    : >"$batch_file"
    exit 0
  fi
  if [ "$child_status" -ne 0 ]; then
    : >"$batch_file"
    echo "TShark capture batch failed with status ${child_status}" >&2
    exit "$child_status"
  fi

  remaining_records=$((capture_limit - captured_total))
  # v2 只保留分钟级时间和结构字段。原始高精度时间仅存在于受保护的临时批文件，
  # 每轮开始即截断；不会写入持久日志。
  awk -F '\t' -v max="$remaining_records" -v output="$log_file" -v count_file="${runtime_directory}/appended-count" -v alpn_index="$raw_alpn_index" '
    function clean(value) {
      sub(/^"/, "", value)
      sub(/"$/, "", value)
      return value
    }
    function normalize_alpn(raw_value, protocol_value, protocol_count, protocol_items, index, token, result) {
      protocol_value = clean(raw_value)
      if (protocol_value == "") {
        return "\"\""
      }
      protocol_count = split(protocol_value, protocol_items, ",")
      result = ""
      for (index = 1; index <= protocol_count; index++) {
        token = protocol_items[index]
        if (!(token == "h2" || token == "http/1.1" || token == "http/1.0" || token == "h3" || token ~ /^h3-[0-9]+$/ || token == "acme-tls/1")) {
          token = "other"
        }
        result = result (result == "" ? "" : ",") token
      }
      return "\"" result "\""
    }
    NF >= 3 && written < max {
      timestamp = clean($1)
      ja3 = clean($2)
      ja4 = clean($3)
      if (timestamp !~ /^[0-9]+([.][0-9]+)?$/ || ja3 == "" || ja4 == "") {
        next
      }
      observed_minute = int(timestamp / 60) * 60
      printf "2\t%d", observed_minute >> output
      for (i = 2; i <= NF; i++) {
        output_value = $i
        if (i == alpn_index) {
          output_value = normalize_alpn(output_value)
        }
        printf "\t%s", output_value >> output
      }
      printf "\n" >> output
      written++
    }
    END { print written + 0 > count_file }
  ' "$batch_file"
  # 原始秒级时间与未归一化 ALPN 只用于本轮转换，转换后立即清空临时文件。
  : >"$batch_file"
  appended_count="$(cat "${runtime_directory}/appended-count")"
  captured_total=$((captured_total + appended_count))
done

echo "TLS fingerprint daily capture reached limit: captured=${captured_total} limit=${capture_limit}"
