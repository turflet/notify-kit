#!/usr/bin/env bash
# Creates deployments/.env with fresh random secrets for production.
# Usage (from repo root):  ./deployments/oracle/gen-env.sh <domain> <email-for-lets-encrypt>
set -euo pipefail

DOMAIN="${1:?usage: gen-env.sh <domain> <acme-email>}"
EMAIL="${2:?usage: gen-env.sh <domain> <acme-email>}"
OUT="$(cd "$(dirname "$0")/.." && pwd)/.env"

if [[ -e "$OUT" ]]; then
  echo "refusing to overwrite $OUT (changing the pepper/encryption key breaks existing data)" >&2
  exit 1
fi

umask 077
cat >"$OUT" <<EOF
NOTIFYKIT_DOMAIN=$DOMAIN
ACME_EMAIL=$EMAIL
POSTGRES_PASSWORD=$(openssl rand -hex 24)
NOTIFYKIT_API_KEY_PEPPER=$(openssl rand -base64 32)
NOTIFYKIT_ENCRYPTION_KEY_1=$(openssl rand -base64 32)
NOTIFYKIT_PLATFORM_TOKEN=$(openssl rand -hex 32)
EOF

echo "wrote $OUT (mode 600). Back it up somewhere safe: losing it means losing access to encrypted data."
