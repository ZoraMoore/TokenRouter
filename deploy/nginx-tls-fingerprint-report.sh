#!/bin/sh

set -eu

capture_timezone="${CAPTURE_TIMEZONE:-Asia/Shanghai}"
current_day="$(TZ="$capture_timezone" date +%F)"

if [ "$#" -gt 0 ]; then
  capture_file="$1"
else
  capture_file="/var/log/nginx-tls-fingerprint/captures-${current_day}.v2.tsv"
  # 切换当天若 v1 已达到日上限，v2 可能只有表头；此时继续报告当天 v1。
  if [ -r "$capture_file" ] && [ -z "$(sed -n '2p' "$capture_file")" ] && [ -r "/var/log/nginx-tls-fingerprint/captures-${current_day}.tsv" ]; then
    capture_file="/var/log/nginx-tls-fingerprint/captures-${current_day}.tsv"
  elif [ ! -r "$capture_file" ]; then
    capture_file="/var/log/nginx-tls-fingerprint/captures-${current_day}.tsv"
  fi
  if [ ! -r "$capture_file" ]; then
    # 兼容按日批次上线前的单文件采集记录。
    capture_file="/var/log/nginx-tls-fingerprint/captures.tsv"
  fi
fi

if [ ! -r "$capture_file" ]; then
  echo "capture file is not readable: $capture_file" >&2
  exit 2
fi

first_field="$(sed -n '1{s/\t.*//;s/^"//;s/"$//;p;}' "$capture_file")"
case "$first_field" in
  schema_version)
    capture_format='v2_tsv'
    ;;
  frame.time_epoch)
    capture_format='v1_tsv'
    ;;
  *)
    echo "unsupported TLS fingerprint capture format" >&2
    exit 2
    ;;
esac

metadata_file="${capture_file%.tsv}.meta"
metadata_value() {
  metadata_key="$1"
  if [ ! -r "$metadata_file" ]; then
    return 0
  fi
  awk -F '=' -v key="$metadata_key" '
    $1 == key {
      sub(/^[^=]*=/, "")
      print
      exit
    }
  ' "$metadata_file"
}

packet_drop_status="$(metadata_value packet_drop_status)"
packet_drop_reason="$(metadata_value packet_drop_reason)"
capture_filter_mode="$(metadata_value capture_filter_mode)"
capture_filter_loss_risk="$(metadata_value capture_filter_loss_risk)"
capture_snaplen="$(metadata_value capture_snaplen)"
timestamp_precision="$(metadata_value timestamp_precision)"
missing_optional_fields="$(metadata_value missing_optional_fields)"
if [ -z "$packet_drop_status" ]; then
  packet_drop_status='not_recorded'
fi
if [ -z "$packet_drop_reason" ]; then
  packet_drop_reason='unknown_legacy_capture'
fi
if [ -z "$capture_filter_mode" ]; then
  capture_filter_mode='unknown_legacy_capture'
fi
if [ -z "$capture_filter_loss_risk" ]; then
  capture_filter_loss_risk='unknown_legacy_capture'
fi
if [ -z "$capture_snaplen" ]; then
  capture_snaplen='unknown_legacy_capture'
fi
if [ -z "$timestamp_precision" ]; then
  timestamp_precision='subsecond_legacy_capture'
fi
if [ -z "$missing_optional_fields" ]; then
  missing_optional_fields='not_recorded'
fi

# 所有报告均是匿名被动样本，不能仅凭出现频率晋升为出站 TLS 模板。
printf '# format=%s\n' "$capture_format"
printf '%s\n' '# collection_mode=anonymous_passive'
printf '%s\n' '# promotion_eligible=false'
printf '# packet_drop_status=%s\n' "$packet_drop_status"
printf '# packet_drop_reason=%s\n' "$packet_drop_reason"
printf '# capture_filter_mode=%s\n' "$capture_filter_mode"
printf '# capture_filter_loss_risk=%s\n' "$capture_filter_loss_risk"
printf '# capture_snaplen=%s\n' "$capture_snaplen"
printf '# timestamp_precision=%s\n' "$timestamp_precision"
printf '# missing_optional_fields=%s\n' "$missing_optional_fields"

# 同一个解析器通过表头别名兼容旧版固定列和 v2 自描述列。完整度只表示字段
# 是否被观察到；TLS 1.2 合法地缺少 key share 等字段，空值不等于采集错误。
awk -F '\t' '
  function clean(value) {
    sub(/^"/, "", value)
    sub(/"$/, "", value)
    return value
  }
  function set_alias(alias_name, v2_name, v1_name) {
    if (v2_name in header_index) {
      field_index[alias_name] = header_index[v2_name]
    } else if (v1_name in header_index) {
      field_index[alias_name] = header_index[v1_name]
    }
  }
  function value(alias_name) {
    if (!(alias_name in field_index)) {
      return ""
    }
    return clean($(field_index[alias_name]))
  }
  function list_count(list_value, list_items, count) {
    if (list_value == "") {
      return 0
    }
    count = split(list_value, list_items, ",")
    return count
  }
  function percentage(part, whole) {
    if (whole == 0) {
      return 0
    }
    return 100 * part / whole
  }
  NR == 1 {
    for (i = 1; i <= NF; i++) {
      header_index[clean($i)] = i
    }
    set_alias("schema_version", "schema_version", "")
    set_alias("observed_time", "observed_minute_epoch", "frame.time_epoch")
    set_alias("ja3", "ja3", "tls.handshake.ja3")
    set_alias("ja4", "ja4", "tls.handshake.ja4")
    set_alias("ja3_full", "ja3_full", "tls.handshake.ja3_full")
    set_alias("ja4_r", "ja4_r", "tls.handshake.ja4_r")
    set_alias("frame_len", "frame_len", "")
    set_alias("frame_cap_len", "frame_cap_len", "")
    set_alias("record_version", "record_version", "")
    set_alias("record_length", "record_length", "")
    set_alias("handshake_version", "handshake_version", "")
    set_alias("handshake_length", "handshake_length", "")
    set_alias("session_id_length", "session_id_length", "")
    set_alias("compression_method", "compression_method", "")
    set_alias("compression_methods", "compression_methods", "")
    set_alias("compression_methods_length", "compression_methods_length", "")
    set_alias("extensions_length", "extensions_length", "")
    set_alias("cipher_suites", "cipher_suites", "tls.handshake.ciphersuite")
    set_alias("extension_types", "extension_types", "tls.handshake.extension.type")
    set_alias("extension_lengths", "extension_lengths", "")
    set_alias("supported_groups", "supported_groups", "tls.handshake.extensions_supported_group")
    set_alias("supported_groups_length", "supported_groups_length", "")
    set_alias("signature_algorithms", "signature_algorithms", "tls.handshake.sig_hash_alg")
    set_alias("alpn", "alpn", "tls.handshake.extensions_alpn_str")
    set_alias("alpn_extension_length", "alpn_extension_length", "")
    set_alias("supported_versions", "supported_versions", "tls.handshake.extensions.supported_version")
    set_alias("supported_versions_length", "supported_versions_length", "")
    set_alias("key_share_groups", "key_share_groups", "tls.handshake.extensions_key_share_group")
    set_alias("key_share_client_length", "key_share_client_length", "")
    set_alias("key_share_exchange_lengths", "key_share_exchange_lengths", "")
    set_alias("psk_modes", "psk_modes", "tls.extension.psk_ke_mode")
    set_alias("psk_modes_length", "psk_modes_length", "")
    set_alias("ec_point_formats", "ec_point_formats", "tls.handshake.extensions_ec_point_format")
    set_alias("ec_point_formats_length", "ec_point_formats_length", "")
    set_alias("status_request_types", "status_request_types", "")
    set_alias("alps_extension_length", "alps_extension_length", "")
    completeness_fields = "ja3 ja4 ja3_full ja4_r frame_len frame_cap_len record_version record_length handshake_version handshake_length session_id_length compression_method compression_methods compression_methods_length extensions_length cipher_suites extension_types extension_lengths supported_groups supported_groups_length signature_algorithms alpn alpn_extension_length supported_versions supported_versions_length key_share_groups key_share_client_length key_share_exchange_lengths psk_modes psk_modes_length ec_point_formats ec_point_formats_length status_request_types alps_extension_length"
    completeness_count = split(completeness_fields, completeness_order, " ")
    next
  }
  {
    if (("schema_version" in field_index) && value("schema_version") != "2") {
      next
    }
    if (value("ja3") == "" || value("ja4") == "") {
      next
    }
    records++
    for (i = 1; i <= completeness_count; i++) {
      field_name = completeness_order[i]
      if ((field_name in field_index) && value(field_name) != "") {
        present[field_name]++
      }
    }
    if (value("ja3_full") != "" && value("ja4_r") != "" && value("cipher_suites") != "" && value("extension_types") != "" && value("extension_lengths") != "") {
      baseline_complete++
    }
    if (value("extension_types") != "" && value("extension_lengths") != "" && list_count(value("extension_types")) == list_count(value("extension_lengths"))) {
      extension_pairs_aligned++
    }
    frame_len = value("frame_len") + 0
    frame_cap_len = value("frame_cap_len") + 0
    if (frame_len > 0 && frame_cap_len > 0 && frame_cap_len < frame_len) {
      snaplen_truncated++
    }
  }
  END {
    printf "# records=%d\n", records
    printf "# baseline_fields_complete=%d/%d(%.1f%%)\n", baseline_complete, records, percentage(baseline_complete, records)
    if ("extension_lengths" in field_index) {
      printf "# extension_type_length_pairs_aligned=%d/%d(%.1f%%)\n", extension_pairs_aligned, records, percentage(extension_pairs_aligned, records)
    } else {
      print "# extension_type_length_pairs_aligned=unavailable"
    }
    if (("frame_len" in field_index) && ("frame_cap_len" in field_index)) {
      printf "# snaplen_truncated_records=%d/%d(%.1f%%)\n", snaplen_truncated, records, percentage(snaplen_truncated, records)
    } else {
      print "# snaplen_truncated_records=unavailable"
    }
    for (i = 1; i <= completeness_count; i++) {
      field_name = completeness_order[i]
      if (field_name in field_index) {
        printf "# completeness.%s=%d/%d(%.1f%%)\n", field_name, present[field_name] + 0, records, percentage(present[field_name] + 0, records)
      } else {
        printf "# completeness.%s=unavailable\n", field_name
      }
    }
  }
' "$capture_file"

printf 'count\tja3\tja4\tfirst_seen_epoch\tlast_seen_epoch\n'

# 报告只按 JA3/JA4 聚合，不输出连接级明细。
awk -F '\t' '
  function clean(value) {
    sub(/^"/, "", value)
    sub(/"$/, "", value)
    return value
  }
  NR == 1 {
    for (i = 1; i <= NF; i++) {
      name = clean($i)
      header_index[name] = i
    }
    if ("schema_version" in header_index) {
      schema_index = header_index["schema_version"]
      time_index = header_index["observed_minute_epoch"]
      ja3_index = header_index["ja3"]
      ja4_index = header_index["ja4"]
    } else {
      time_index = header_index["frame.time_epoch"]
      ja3_index = header_index["tls.handshake.ja3"]
      ja4_index = header_index["tls.handshake.ja4"]
    }
    next
  }
  {
    if (schema_index > 0 && clean($(schema_index)) != "2") {
      next
    }
    observed = clean($(time_index))
    ja3_value = clean($(ja3_index))
    ja4_value = clean($(ja4_index))
    if (observed == "" || ja3_value == "" || ja4_value == "") {
      next
    }
    key = ja3_value SUBSEP ja4_value
    count[key]++
    if (!(key in first) || observed < first[key]) {
      first[key] = observed
    }
    if (!(key in last) || observed > last[key]) {
      last[key] = observed
    }
    ja3[key] = ja3_value
    ja4[key] = ja4_value
  }
  END {
    for (key in count) {
      printf "%d\t%s\t%s\t%s\t%s\n", count[key], ja3[key], ja4[key], first[key], last[key]
    }
  }
' "$capture_file" | LC_ALL=C sort -t "$(printf '\t')" -k1,1nr
