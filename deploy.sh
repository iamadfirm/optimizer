#!/usr/bin/env bash
#
# AetherAI Video Service — one-shot VPS deploy/update script.
#
# Usage (as root):
#   ./deploy.sh                    # first-time install OR update in place
#   ./deploy.sh --skip-tls         # don't run certbot (useful before DNS is set)
#   ./deploy.sh --domain=video.aetherai.ph --email=you@example.com
#
# Idempotent: safe to re-run. On each run it:
#   1. Installs missing system packages (apt).
#   2. Installs/updates Go to the pinned version.
#   3. Creates the service user, directories, env file template (first run only).
#   4. Builds the Go binary into /opt/aetherai-video/bin/.
#   5. Installs/updates the systemd unit and nginx config.
#   6. (Optional) Runs certbot to get/renew a TLS cert.
#   7. Reloads systemd + nginx and restarts the service.
#
# Designed for Ubuntu 22.04 / 24.04 LTS and Debian 12. Other distros may need
# manual tweaks to the apt package list.

set -euo pipefail

# --------------------------------------------------------------------
# Config — override by exporting env vars before invoking, or via flags.
# --------------------------------------------------------------------
GO_VERSION="${GO_VERSION:-1.22.8}"
SERVICE_USER="${SERVICE_USER:-aetherai-video}"
INSTALL_DIR="${INSTALL_DIR:-/opt/aetherai-video}"
CONFIG_DIR="${CONFIG_DIR:-/etc/aetherai-video}"
DATA_DIR="${DATA_DIR:-/var/lib/aetherai-video}"
SCRATCH_DIR="${SCRATCH_DIR:-${DATA_DIR}/scratch}"
SERVICE_NAME="${SERVICE_NAME:-aetherai-video}"
NGINX_CONF="${NGINX_CONF:-/etc/nginx/sites-available/${SERVICE_NAME}}"
NGINX_LINK="${NGINX_LINK:-/etc/nginx/sites-enabled/${SERVICE_NAME}}"

DOMAIN="${DOMAIN:-}"
LETSENCRYPT_EMAIL="${LETSENCRYPT_EMAIL:-}"
SKIP_TLS="${SKIP_TLS:-0}"

# Where this script lives — the Go source is expected at ../<current-dir>
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SOURCE_DIR="${SCRIPT_DIR}"

# --------------------------------------------------------------------
# Arg parsing
# --------------------------------------------------------------------
for arg in "$@"; do
  case "$arg" in
    --domain=*) DOMAIN="${arg#*=}" ;;
    --email=*)  LETSENCRYPT_EMAIL="${arg#*=}" ;;
    --skip-tls) SKIP_TLS=1 ;;
    --help|-h)
      sed -n '2,20p' "$0"
      exit 0
      ;;
    *) echo "unknown flag: $arg" >&2; exit 1 ;;
  esac
done

# --------------------------------------------------------------------
# Helpers
# --------------------------------------------------------------------
log()  { printf '\033[1;34m[deploy]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n'   "$*"; }
die()  { printf '\033[1;31m[fail]\033[0m %s\n'   "$*" >&2; exit 1; }

require_root() {
  if [[ $EUID -ne 0 ]]; then
    die "Run this script as root (try: sudo $0)"
  fi
}

apt_install() {
  local pkgs=("$@")
  local missing=()
  for p in "${pkgs[@]}"; do
    if ! dpkg -s "$p" >/dev/null 2>&1; then
      missing+=("$p")
    fi
  done
  if [[ ${#missing[@]} -gt 0 ]]; then
    log "Installing: ${missing[*]}"
    DEBIAN_FRONTEND=noninteractive apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "${missing[@]}"
  fi
}

ensure_user() {
  if ! id "$SERVICE_USER" >/dev/null 2>&1; then
    log "Creating system user $SERVICE_USER"
    useradd --system --home-dir "$INSTALL_DIR" --shell /usr/sbin/nologin "$SERVICE_USER"
  fi
}

ensure_dirs() {
  install -d -m 0755 "$INSTALL_DIR" "$INSTALL_DIR/bin"
  install -d -m 0755 "$CONFIG_DIR"
  install -d -m 0755 -o "$SERVICE_USER" -g "$SERVICE_USER" "$DATA_DIR" "$SCRATCH_DIR"
}

ensure_env_file() {
  local env_file="${CONFIG_DIR}/env"
  if [[ ! -f "$env_file" ]]; then
    log "Creating env template at $env_file"
    install -m 0640 "${SOURCE_DIR}/.env.example" "$env_file"
    # Override dev defaults for production paths.
    sed -i "s|^SCRATCH_DIR=.*|SCRATCH_DIR=${SCRATCH_DIR}|" "$env_file"
    chown root:"$SERVICE_USER" "$env_file"
    warn "Edit $env_file with real values, then re-run this script."
    warn "You must also place your GCS key JSON at ${CONFIG_DIR}/gcs-key.json (chmod 640, owner root:${SERVICE_USER})."
    EXIT_AFTER_CONFIG=1
    return
  fi
  # Re-tighten perms in case they drifted.
  chown root:"$SERVICE_USER" "$env_file"
  chmod 0640 "$env_file"
  if [[ -f "${CONFIG_DIR}/gcs-key.json" ]]; then
    chown root:"$SERVICE_USER" "${CONFIG_DIR}/gcs-key.json"
    chmod 0640 "${CONFIG_DIR}/gcs-key.json"
  fi
}

install_go() {
  local current=""
  if command -v go >/dev/null 2>&1; then
    current="$(go version | awk '{print $3}' | sed 's/^go//')"
  fi
  if [[ "$current" == "$GO_VERSION" ]]; then
    return
  fi
  log "Installing Go ${GO_VERSION} (current: ${current:-none})"
  local arch
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) die "unsupported arch: $(uname -m)" ;;
  esac
  local tarball="/tmp/go${GO_VERSION}.linux-${arch}.tar.gz"
  curl -fsSL -o "$tarball" "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz"
  rm -rf /usr/local/go
  tar -C /usr/local -xzf "$tarball"
  rm -f "$tarball"
  if ! grep -q '/usr/local/go/bin' /etc/profile.d/go.sh 2>/dev/null; then
    echo 'export PATH=/usr/local/go/bin:$PATH' > /etc/profile.d/go.sh
    chmod 0644 /etc/profile.d/go.sh
  fi
  export PATH=/usr/local/go/bin:$PATH
}

build_binary() {
  log "Building binary from $SOURCE_DIR"
  local go_bin="/usr/local/go/bin/go"
  [[ -x "$go_bin" ]] || go_bin="$(command -v go)"
  [[ -x "$go_bin" ]] || die "go not found"

  # Build as root; install as root-owned binary.
  (
    cd "$SOURCE_DIR"
    GOCACHE="/tmp/aetherai-video-gocache" \
    GOMODCACHE="/tmp/aetherai-video-gomod" \
    "$go_bin" build -o "$INSTALL_DIR/bin/server.new" ./cmd/server
  )
  chmod 0755 "$INSTALL_DIR/bin/server.new"
  mv "$INSTALL_DIR/bin/server.new" "$INSTALL_DIR/bin/server"
}

install_systemd() {
  local unit_src="${SOURCE_DIR}/systemd/${SERVICE_NAME}.service"
  local unit_dst="/etc/systemd/system/${SERVICE_NAME}.service"
  if ! cmp -s "$unit_src" "$unit_dst" 2>/dev/null; then
    log "Installing systemd unit to $unit_dst"
    install -m 0644 "$unit_src" "$unit_dst"
    systemctl daemon-reload
  fi
  systemctl enable "${SERVICE_NAME}" >/dev/null 2>&1 || true
}

install_nginx() {
  if [[ -z "$DOMAIN" ]]; then
    warn "DOMAIN not set — skipping nginx config. Pass --domain=<fqdn> or export DOMAIN to enable."
    return
  fi

  log "Writing nginx config for $DOMAIN"
  sed "s|__DOMAIN__|${DOMAIN}|g" "${SOURCE_DIR}/nginx/aetherai-video.conf.tpl" > "$NGINX_CONF"

  # Before we have certs, replace the ssl_certificate lines with snakeoil so nginx -t passes.
  if [[ ! -f "/etc/letsencrypt/live/${DOMAIN}/fullchain.pem" ]]; then
    apt_install ssl-cert
    sed -i \
      -e "s|/etc/letsencrypt/live/${DOMAIN}/fullchain.pem|/etc/ssl/certs/ssl-cert-snakeoil.pem|" \
      -e "s|/etc/letsencrypt/live/${DOMAIN}/privkey.pem|/etc/ssl/private/ssl-cert-snakeoil.key|" \
      "$NGINX_CONF"
  fi

  [[ -L "$NGINX_LINK" ]] || ln -s "$NGINX_CONF" "$NGINX_LINK"
  rm -f /etc/nginx/sites-enabled/default

  if ! nginx -t >/dev/null 2>&1; then
    warn "nginx -t failed; dumping output:"
    nginx -t
    die "nginx config invalid"
  fi
  systemctl reload nginx
}

run_certbot() {
  if [[ "$SKIP_TLS" == "1" ]]; then
    warn "--skip-tls set — not running certbot"
    return
  fi
  if [[ -z "$DOMAIN" ]]; then
    warn "DOMAIN not set — skipping TLS"
    return
  fi
  if [[ -f "/etc/letsencrypt/live/${DOMAIN}/fullchain.pem" ]]; then
    log "Existing cert found for $DOMAIN; certbot renew handles it."
    return
  fi
  if [[ -z "$LETSENCRYPT_EMAIL" ]]; then
    warn "LETSENCRYPT_EMAIL not set — skipping cert issuance. Pass --email=<addr>."
    return
  fi

  log "Requesting Let's Encrypt cert for $DOMAIN"
  certbot --nginx -d "$DOMAIN" --non-interactive --agree-tos -m "$LETSENCRYPT_EMAIL" --redirect || {
    warn "certbot failed — check DNS, firewall (port 80 open?), and rerun."
    return
  }
  # certbot rewrites nginx config; reload.
  systemctl reload nginx
}

configure_firewall() {
  if ! command -v ufw >/dev/null 2>&1; then
    return
  fi
  if ufw status | grep -q "Status: active"; then
    log "Ensuring UFW allows SSH, HTTP, HTTPS"
    ufw allow 22/tcp >/dev/null 2>&1 || true
    ufw allow 80/tcp >/dev/null 2>&1 || true
    ufw allow 443/tcp >/dev/null 2>&1 || true
  fi
}

restart_service() {
  log "Restarting ${SERVICE_NAME}"
  systemctl restart "${SERVICE_NAME}"
  sleep 1
  if systemctl is-active --quiet "${SERVICE_NAME}"; then
    log "Service is active."
  else
    warn "Service failed to start — showing last 40 lines of logs:"
    journalctl -u "${SERVICE_NAME}" -n 40 --no-pager
    exit 1
  fi
}

# --------------------------------------------------------------------
# Main
# --------------------------------------------------------------------
require_root

log "=== AetherAI Video Service deploy ==="
log "source:  $SOURCE_DIR"
log "install: $INSTALL_DIR"
log "config:  $CONFIG_DIR"
log "data:    $DATA_DIR"
[[ -n "$DOMAIN" ]] && log "domain:  $DOMAIN"

apt_install curl ca-certificates gnupg tar ffmpeg nginx certbot python3-certbot-nginx ufw

ensure_user
ensure_dirs

EXIT_AFTER_CONFIG=0
ensure_env_file
if [[ "$EXIT_AFTER_CONFIG" == "1" ]]; then
  log "Config template created. Edit and re-run this script."
  exit 0
fi

install_go
build_binary
install_systemd
install_nginx
configure_firewall
run_certbot

restart_service

log "=== deploy complete ==="
log "health check: curl -fsS http://127.0.0.1:8080/healthz"
[[ -n "$DOMAIN" ]] && log "public URL:  https://${DOMAIN}/healthz"
