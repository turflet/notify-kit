#!/usr/bin/env bash
# One-time preparation of a fresh Oracle Cloud Ubuntu VM (ARM or x86).
# Usage on the VM:  sudo ./deployments/oracle/setup-vm.sh
set -euo pipefail

if [[ $EUID -ne 0 ]]; then echo "run with sudo" >&2; exit 1; fi
TARGET_USER="${SUDO_USER:-ubuntu}"

echo "==> Installing Docker Engine + Compose plugin"
if ! command -v docker >/dev/null; then
  curl -fsSL https://get.docker.com | sh
fi
usermod -aG docker "$TARGET_USER"
systemctl enable --now docker

echo "==> Opening ports 80 and 443 in the VM's iptables"
# Oracle's Ubuntu images ship iptables rules that REJECT everything except SSH.
for port in 80 443; do
  iptables -C INPUT -p tcp --dport "$port" -j ACCEPT 2>/dev/null \
    || iptables -I INPUT 5 -p tcp --dport "$port" -m state --state NEW -j ACCEPT
done
iptables -C INPUT -p udp --dport 443 -j ACCEPT 2>/dev/null \
  || iptables -I INPUT 5 -p udp --dport 443 -j ACCEPT
if command -v netfilter-persistent >/dev/null; then
  netfilter-persistent save
fi

echo "==> Adding 2 GB swap (helps small shapes during docker builds)"
if ! swapon --show | grep -q /swapfile; then
  fallocate -l 2G /swapfile
  chmod 600 /swapfile
  mkswap /swapfile
  swapon /swapfile
  echo '/swapfile none swap sw 0 0' >> /etc/fstab
fi

echo "==> Done. Log out and back in so '$TARGET_USER' can run docker without sudo."
