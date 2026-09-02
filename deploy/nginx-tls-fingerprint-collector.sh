#!/bin/sh

set -eu

# 旁路采集只读取 TLS ClientHello，不保存 IP、HTTP 头、请求体或原始数据包。
# CAPTURE_SNI 只允许普通 DNS 主机名，避免环境变量被拼入 Wireshark 过滤表达式。
capture_sni="${CAPTURE_SNI:-api.scienceedu.me}"
log_directory="${LOGS_DIRECTORY:-/var/log/nginx-tls-fingerprint}"
log_file="${log_directory}/captures.tsv"
case "$capture_sni" in
  ''|*[!A-Za-z0-9.-]*)
    echo "CAPTURE_SNI must be a DNS hostname" >&2
    exit 2
    ;;
esac

display_filter="tls.handshake.type == 1 && tls.handshake.extensions_server_name == \"${capture_sni}\""

# TSV 每行代表一次 ClientHello。重复字段以逗号聚合，便于后续生成 TLS 模板。
# systemd 的 LogsDirectory 会在启动命令前创建并授权目录。
exec /usr/bin/tshark \
  -l \
  -n \
  -i any \
  -f 'tcp dst port 443' \
  -Y "$display_filter" \
  -T fields \
  -E header=y \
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
  >>"$log_file"
