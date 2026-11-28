#!/usr/bin/env bash
# Creates deployments/.env with fresh random secrets for the home-laptop deployment.
# Usage (from repo root):  ./deployments/home/gen-env.sh
set -euo pipefail
OUT="$(cd "$(dirname "$0")/.." && pwd)/.env"
if [[ -e "$OUT" ]]; then
  echo "refusing to overwrite $OUT (changing the pepper/encryption key breaks existing data)" >&2
  exit 1
fi
umask 077
cat >"$OUT" <<ENV
# Paste the token from Cloudflare Zero Trust → Networks → Tunnels → your tunnel → Docker command.
CLOUDFLARE_TUNNEL_TOKEN=
POSTGRES_PASSWORD=$(openssl rand -hex 24)
NOTIFYKIT_API_KEY_PEPPER=$(openssl rand -base64 32)
NOTIFYKIT_ENCRYPTION_KEY_1=$(openssl rand -base64 32)
NOTIFYKIT_PLATFORM_TOKEN=$(openssl rand -hex 32)
ENV
echo "wrote $OUT (mode 600). Fill in CLOUDFLARE_TUNNEL_TOKEN, and back the file up: losing it loses encrypted data."
