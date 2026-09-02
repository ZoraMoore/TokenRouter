#!/bin/sh

set -eu

if [ "$(id -u)" -ne 0 ]; then
  echo "must run as root" >&2
  exit 1
fi

script_dir="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"

if ! command -v tshark >/dev/null 2>&1; then
  echo "tshark is required; install Wireshark/TShark 4.2 or newer first" >&2
  exit 1
fi

# 启动前确认当前 TShark 提供采集文件依赖的 JA3/JA4 字段。
for required_field in tls.handshake.ja3 tls.handshake.ja4 tls.handshake.ja4_r; do
  if ! tshark -G fields 2>/dev/null | grep -Fq "$required_field"; then
    echo "tshark does not provide required field: $required_field" >&2
    exit 1
  fi
done

# 固定系统用户保证每日文件在 service 重启后仍可追加，同时禁止交互登录。
if ! getent passwd nginx-tls-fingerprint >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /nonexistent --shell /usr/sbin/nologin nginx-tls-fingerprint
fi

systemctl stop nginx-tls-fingerprint-collector.service 2>/dev/null || true
systemctl disable nginx-tls-fingerprint-collector.service 2>/dev/null || true

install -D -m 0755 "$script_dir/nginx-tls-fingerprint-collector.sh" /usr/local/libexec/nginx-tls-fingerprint-collector
install -D -m 0755 "$script_dir/nginx-tls-fingerprint-report.sh" /usr/local/sbin/nginx-tls-fingerprint-report
install -D -m 0644 "$script_dir/nginx-tls-fingerprint-collector.service" /etc/systemd/system/nginx-tls-fingerprint-collector.service
install -D -m 0644 "$script_dir/nginx-tls-fingerprint-collector.timer" /etc/systemd/system/nginx-tls-fingerprint-collector.timer
install -D -m 0644 "$script_dir/nginx-tls-fingerprint-logrotate" /etc/logrotate.d/nginx-tls-fingerprint

systemctl daemon-reload
systemctl enable --now nginx-tls-fingerprint-collector.timer
# 安装时立即开始当天剩余批次；达到日上限时会正常保持 inactive 到次日。
systemctl start nginx-tls-fingerprint-collector.service
