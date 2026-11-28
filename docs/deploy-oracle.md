# Deploying on Oracle Cloud Always Free

Everything (Caddy/TLS, API, worker, PostgreSQL, Redis) runs on one free VM with
`deployments/docker-compose.prod.yml`.

```text
Internet ─HTTPS─▶ caddy :443 ─▶ api :8080
                  worker, postgres, redis   (private Docker network, no public ports)
```

## 1. Create the VM (Oracle console)

1. Sign up at <https://www.oracle.com/cloud/free/> (a card is needed for verification; Always Free resources are not charged).
2. **Compute → Instances → Create instance**
   * Image: **Canonical Ubuntu 24.04**
   * Shape: **VM.Standard.A1.Flex** (Ampere ARM), e.g. 2 OCPU / 12 GB (free up to 4 OCPU / 24 GB total).
     If you get "Out of capacity", try another availability domain or retry later,
     or use **VM.Standard.E2.1.Micro** (x86, 1 GB, also free; slower builds).
   * Networking: keep "Assign a public IPv4 address" checked.
   * SSH keys: upload your public key (`~/.ssh/id_ed25519.pub`) or download the generated one.
3. Note the instance's **public IP**.

## 2. Open ports 80 and 443 (Oracle console)

**Networking → Virtual cloud networks → your VCN → Subnet → Default security list → Add ingress rules**

| Source CIDR | Protocol | Destination port |
|---|---|---|
| `0.0.0.0/0` | TCP | `80` |
| `0.0.0.0/0` | TCP | `443` |

(The VM's own iptables are opened by `setup-vm.sh` in step 4. Both are needed.)

## 3. Pick a domain

* Own a domain: add an **A record** `notify.yourdomain.com → <public IP>`.
* No domain: use `<public-ip>.sslip.io` (e.g. `140.238.1.2.sslip.io`), which already resolves to your IP.

## 4. Prepare the VM

```bash
ssh ubuntu@<public-ip>
git clone https://github.com/turflet/notify-kit.git   # private repo: use a deploy key or a GitHub token
cd notify-kit
sudo ./deployments/oracle/setup-vm.sh
exit            # log out and back in so docker works without sudo
```

## 5. Configure secrets

```bash
ssh ubuntu@<public-ip>
cd notify-kit
./deployments/oracle/gen-env.sh notify.yourdomain.com you@example.com
```

This writes `deployments/.env` with random secrets. **Copy it somewhere safe** (password
manager). Losing the pepper or encryption key makes API keys and stored provider credentials unusable.

## 6. Start

```bash
cd deployments
docker compose -f docker-compose.prod.yml --env-file .env up -d --build
docker compose -f docker-compose.prod.yml ps        # migrate should be "exited (0)", the rest "running"
curl https://notify.yourdomain.com/healthz          # {"status":"ok"}
curl https://notify.yourdomain.com/readyz
```

The first build takes a few minutes. Caddy gets the TLS certificate on the first request.

## Day-2 operations

```bash
cd ~/notify-kit/deployments
alias dc='docker compose -f docker-compose.prod.yml --env-file .env'

dc logs -f api worker                 # logs
git pull && dc up -d --build          # deploy a new version (migrate re-runs automatically)
dc restart worker                     # restart one service
dc exec postgres pg_dump -U notifykit notifykit | gzip > ~/backup-$(date +%F).sql.gz   # backup
```

Back up the database regularly and keep copies off the VM (Oracle also gives free Object Storage).

## Troubleshooting

| Symptom | Check |
|---|---|
| `curl` times out | Security list ingress rules (step 2) and `sudo iptables -L INPUT -n` show 80/443 ACCEPT |
| Caddy logs show ACME / certificate errors | DNS A record points to this IP; port 80 is reachable from the internet |
| `migrate` exits non-zero | `dc logs migrate` |
| `/readyz` not OK | `dc logs postgres redis`; `dc ps` |
