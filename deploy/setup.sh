#!/usr/bin/env bash
# One-time production bootstrap for mailcrate.dev on Debian.
# Staged files (binary, web/dist, env.prod, Caddyfile, mailcrate.service)
# must already be at /home/limao/mailcrate/stage/.
# Run with sudo: sudo bash /home/limao/mailcrate/stage/setup.sh
set -euo pipefail

DOMAIN=mailcrate.dev
STAGE=/home/limao/mailcrate/stage
RELEASE_DIR=$(ls -1dt "$STAGE"/20* 2>/dev/null | head -1)
if [[ -z "${RELEASE_DIR:-}" || ! -d "$RELEASE_DIR" ]]; then
  echo "no staged release directory under $STAGE" >&2
  exit 1
fi
RELEASE=$(basename "$RELEASE_DIR")
APP_USER=mailcrate
APP_DIR=/opt/mailcrate
ENV_FILE=/etc/mailcrate.env

echo "==> release: $RELEASE"

# 1. Packages. Local Redis is only needed when REDIS_URL targets mailcrate.dev.
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y certbot
REDIS_URL_FROM_ENV=$(grep -E '^REDIS_URL=' "$STAGE/env.prod" | head -1 | cut -d= -f2- || true)
NEED_LOCAL_REDIS=0
case "$REDIS_URL_FROM_ENV" in
  rediss://*@mailcrate.dev:*) NEED_LOCAL_REDIS=1 ;;
esac
if [[ $NEED_LOCAL_REDIS -eq 1 ]]; then
  apt-get install -y redis-server
fi

# 2. Caddy binary (Cloudsmith repo does not cover trixie, so use the release tarball)
if ! command -v caddy >/dev/null 2>&1; then
  ver=$(curl -fsSL https://api.github.com/repos/caddyserver/caddy/releases/latest |
    grep -oP '"tag_name":\s*"v\K[0-9.]+' | head -1)
  curl -fsSL -o /tmp/caddy.tgz "https://github.com/caddyserver/caddy/releases/download/v${ver}/caddy_${ver}_linux_amd64.tar.gz"
  tar -xzf /tmp/caddy.tgz -C /usr/local/bin caddy
  cat > /etc/systemd/system/caddy.service <<'EOF'
[Unit]
Description=Caddy web server
After=network-online.target
Wants=network-online.target

[Service]
Type=notify
Environment=HOME=/var/lib/caddy
StateDirectory=caddy
ExecStart=/usr/local/bin/caddy run --environ --config /etc/caddy/Caddyfile
ExecReload=/usr/local/bin/caddy reload --config /etc/caddy/Caddyfile
LimitNOFILE=1048576
TimeoutStopSec=5s
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
ProtectHome=true
ProtectSystem=full
PrivateDevices=true

[Install]
WantedBy=multi-user.target
EOF
fi

# 3. Certificate via HTTP-01 (port 80 must be free and DNS must point here)
# The service user must exist before certificate permissions are adjusted.
id -u "$APP_USER" >/dev/null 2>&1 || useradd --system --home-dir "$APP_DIR" "$APP_USER"
if [[ ! -d /etc/letsencrypt/live/$DOMAIN ]]; then
  certbot certonly --standalone --non-interactive --agree-tos -m me@devbug.site \
    -d "$DOMAIN" -d "smtp.$DOMAIN" -d "imap.$DOMAIN"
fi
# Let the service user read the certificate and private key.
chgrp "$APP_USER" /etc/letsencrypt/live /etc/letsencrypt/archive
chmod 750 /etc/letsencrypt/live /etc/letsencrypt/archive
chgrp "$APP_USER" "/etc/letsencrypt/archive/$DOMAIN"
chmod 750 "/etc/letsencrypt/archive/$DOMAIN"
chgrp "$APP_USER" /etc/letsencrypt/archive/$DOMAIN/*.pem
chmod 640 /etc/letsencrypt/archive/$DOMAIN/*.pem

# certbot uses the standalone plugin, so Caddy must release port 80 during renewal.
RENEWAL_CONF="/etc/letsencrypt/renewal/$DOMAIN.conf"
if [[ -f "$RENEWAL_CONF" ]] && ! grep -q '^pre_hook' "$RENEWAL_CONF"; then
  sed -i '/^\[renewalparams\]/a pre_hook = systemctl stop caddy\npost_hook = systemctl start caddy' "$RENEWAL_CONF"
fi

mkdir -p /etc/letsencrypt/renewal-hooks/deploy
cat > /etc/letsencrypt/renewal-hooks/deploy/mailcrate.sh <<'EOF'
#!/usr/bin/env bash
chgrp mailcrate /etc/letsencrypt/live /etc/letsencrypt/archive
chmod 750 /etc/letsencrypt/live /etc/letsencrypt/archive
chgrp mailcrate /etc/letsencrypt/archive/mailcrate.dev
chmod 750 /etc/letsencrypt/archive/mailcrate.dev
chgrp mailcrate /etc/letsencrypt/archive/mailcrate.dev/*.pem
chmod 640 /etc/letsencrypt/archive/mailcrate.dev/*.pem
systemctl restart mailcrate caddy 2>/dev/null || true
systemctl restart redis-server 2>/dev/null || true
EOF
chmod +x /etc/letsencrypt/renewal-hooks/deploy/mailcrate.sh

# 4. Redis TLS on 6379 using the same certificate
if [[ $NEED_LOCAL_REDIS -eq 1 ]]; then
  if ! grep -q "mailcrate TLS listener" /etc/redis/redis.conf; then
    cat >> /etc/redis/redis.conf <<EOF

# mailcrate TLS listener
port 0
tls-port 6379
tls-cert-file /etc/letsencrypt/live/$DOMAIN/fullchain.pem
tls-key-file /etc/letsencrypt/live/$DOMAIN/privkey.pem
tls-auth-clients no
EOF
  fi
  systemctl enable redis-server
  systemctl restart redis-server
fi

# 5. App layout
mkdir -p "$APP_DIR/releases"
rm -rf "$APP_DIR/releases/$RELEASE"
cp -r "$RELEASE_DIR" "$APP_DIR/releases/"
ln -sfn "$APP_DIR/releases/$RELEASE" "$APP_DIR/current"
chown -R "root:$APP_USER" "$APP_DIR"

# 6. Environment
install -m 640 -o root -g "$APP_USER" "$STAGE/env.prod" "$ENV_FILE"

# 7. Caddy
mkdir -p /etc/caddy
install -m 644 -o root -g root "$STAGE/Caddyfile" /etc/caddy/Caddyfile
systemctl enable caddy
systemctl restart caddy

# 8. Application unit
install -m 644 -o root -g root "$STAGE/mailcrate.service" /etc/systemd/system/mailcrate.service
systemctl daemon-reload
systemctl enable mailcrate
systemctl restart mailcrate

# 9. Firewall (only if ufw is active)
if command -v ufw >/dev/null 2>&1 && ufw status | grep -q "Status: active"; then
  ufw allow 80/tcp
  ufw allow 443/tcp
  ufw allow 2525/tcp
  ufw allow 1143/tcp
fi

echo "==> done. Verify with: curl https://$DOMAIN/health/ready"
