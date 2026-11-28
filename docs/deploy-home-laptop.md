# Deploying on your own laptop (home server) + connecting Turflet

The whole stack runs on one laptop with `deployments/docker-compose.home.yml`. A **Cloudflare
Tunnel** makes it reachable at `https://notify.yourdomain.com`. You don't need a public IP or
port forwarding, and it works behind home-router NAT and mobile-ISP CGNAT. The laptop only makes
outbound connections.

```text
Turflet backend (Vercel) ─HTTPS─▶ Cloudflare ─tunnel─▶ cloudflared ─▶ api :8080
                                                       worker, postgres, redis (private Docker network)
```

## 0. Know the trade-off

A laptop is not a datacenter. When it sleeps, loses Wi-Fi or power, Turflet keeps working:
in-app notifications are stored in Turflet's own DB, and sign-in emails **fall back to SMTP**.
Pushes sent during an outage are logged and **dropped**. Keep the SMTP `EMAIL_*` settings in
Turflet's env as that fallback.

## 1. Prepare the laptop

**Linux (recommended, e.g. Ubuntu Server/Desktop):**

```bash
curl -fsSL https://get.docker.com | sudo sh
sudo usermod -aG docker $USER            # log out/in afterwards
# Don't suspend when the lid closes:
sudo sed -i 's/^#\?HandleLidSwitch=.*/HandleLidSwitch=ignore/; s/^#\?HandleLidSwitchExternalPower=.*/HandleLidSwitchExternalPower=ignore/' /etc/systemd/logind.conf
sudo systemctl restart systemd-logind
sudo systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target
sudo systemctl enable docker             # Docker (and every `restart: unless-stopped` container) starts on boot
```

**macOS:** install Docker Desktop (Settings → General → *Start Docker Desktop when you sign in*),
then stop sleep: `sudo pmset -a sleep 0 disksleep 0 && sudo pmset -a disablesleep 1`. Turn on
System Settings → Users & Groups → automatic login so Docker comes back after a reboot.

Keep the laptop plugged in, on wired Ethernet if you can.

## 2. Create the Cloudflare Tunnel

You need a domain whose DNS is on Cloudflare (the free plan is enough).

1. <https://one.dash.cloudflare.com> → **Networks → Tunnels → Create a tunnel** → *Cloudflared* → name it `notifykit`.
2. On the "Install connector" step choose **Docker**, and copy only the token (the long string after `--token`).
3. **Public hostname**: subdomain `notify`, domain `yourdomain.com`, service **HTTP** → `api:8080`.

## 3. Get the code and secrets

```bash
git clone <your notify-kit repo> && cd notify-kit
./deployments/home/gen-env.sh          # writes deployments/.env with random secrets
nano deployments/.env                  # paste CLOUDFLARE_TUNNEL_TOKEN=...
```

**Back up `deployments/.env`** (in a password manager). If you lose the pepper or encryption key,
every API key and stored provider credential stops working.

## 4. Start

```bash
cd deployments
docker compose -f docker-compose.home.yml --env-file .env up -d --build
docker compose -f docker-compose.home.yml ps   # migrate "exited (0)", the rest "running"
curl http://127.0.0.1:8080/readyz              # on the laptop
curl https://notify.yourdomain.com/healthz     # from anywhere → {"status":"ok"}
```

## 5. Create the Turflet project

```bash
cd ..   # repo root
NOTIFYKIT_URL=https://notify.yourdomain.com ./deployments/home/setup-turflet.sh
```

This creates the `turflet` project and the types the Turflet backend sends:

| Type | Category | Used for |
|---|---|---|
| `LOGIN_CODE` | SECURITY, mandatory | email sign-in codes |
| `BOOKING`, `MATCH`, `SYSTEM` | TRANSACTIONAL | push for `notifications.notify(..., kind=...)` |
| `OFFER` | MARKETING (opt-in) | reserved; broadcasts are still in-app only |

It prints a **server key** and a **management key**, once only. Save both.

## 6. Providers (with the management key)

```bash
export NOTIFYKIT_URL=https://notify.yourdomain.com MANAGEMENT_KEY=nk_live_...
./deployments/local/providers.sh brevo                                   # SMTP login/key + verified sender
./deployments/local/providers.sh firebase ~/turflet-firebase-sa.json     # same Firebase project as the app
```

Each command checks the credentials against the provider before saving them. Use the Firebase
service account that Turflet currently has in `FIREBASE_SERVICE_ACCOUNT`.

## 7. Point Turflet at it

In the Turflet backend env (Vercel → Project → Settings → Environment Variables, and `backend/.env` locally):

```env
NOTIFICATION_SERVICE=notifications.notifykit.NotifyKitNotificationService
NOTIFYKIT_URL=https://notify.yourdomain.com
NOTIFYKIT_API_KEY=nk_live_...   # the SERVER key
```

Then run `python manage.py migrate` (it adds `DeviceToken.notifykit_device_id`) and redeploy.

**Devices:** existing device tokens only live in Turflet's DB. A device moves to NotifyKit the next
time the app calls `POST /api/v1/devices/`. The app does this on sign-in and on app start, so
devices move over without any action from players. To copy them right away:

```bash
python manage.py shell -c "
from notifications.models import DeviceToken; from notifications.notifykit import NotifyKitNotificationService as S
s=S(); [s.register_device(d.user_id, d.token, d.platform) for d in DeviceToken.objects.all()]"
```

Rollback: unset `NOTIFICATION_SERVICE` and Turflet goes back to sending FCM directly.

## Day-2

```bash
cd ~/notify-kit/deployments
alias dc='docker compose -f docker-compose.home.yml --env-file .env'
dc logs -f api worker cloudflared
git pull && dc up -d --build                           # update (migrations re-run)
dc exec postgres pg_dump -U notifykit notifykit | gzip > ~/notifykit-$(date +%F).sql.gz   # backup
```
