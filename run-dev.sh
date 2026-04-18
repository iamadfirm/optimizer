#!/usr/bin/env bash
#
# Local dev runner for the AetherAI video service.
# Loads .env (from this directory), then starts the Go server.
#
# Usage:
#   ./run-dev.sh              # run `go run ./cmd/server` (rebuilds on each start)
#   ./run-dev.sh --build      # compile once to ./bin/server and run that
#   ./run-dev.sh --stop       # kill any instance bound to LISTEN_ADDR's port
#
# Exits 0 on clean shutdown, non-zero on error.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

ENV_FILE="${ENV_FILE:-${SCRIPT_DIR}/.env}"

log()  { printf '\033[1;34m[run]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }

if [[ ! -f "$ENV_FILE" ]]; then
  die "No env file at $ENV_FILE. Copy .env.example to .env and fill it in."
fi

# Load env file (strip comments/blank lines, export everything).
set -a
# shellcheck disable=SC1090
source "$ENV_FILE"
set +a

# Derive the port from LISTEN_ADDR for --stop / port-in-use checks.
PORT="${LISTEN_ADDR##*:}"
[[ -z "$PORT" ]] && PORT=8080

stop_existing() {
  if command -v ss >/dev/null 2>&1; then
    local pid
    pid=$(ss -tlnp 2>/dev/null | awk -v p=":${PORT}" '$0 ~ p {match($0, /pid=[0-9]+/); if (RLENGTH > 0) print substr($0, RSTART+4, RLENGTH-4)}' | head -n1)
    if [[ -n "$pid" ]]; then
      log "Stopping PID $pid on port $PORT"
      kill "$pid" 2>/dev/null || true
      sleep 1
    fi
  fi
}

if [[ "${1:-}" == "--stop" ]]; then
  stop_existing
  log "Stopped."
  exit 0
fi

# Refuse to start if the port is already taken by something else.
if command -v ss >/dev/null 2>&1 && ss -tln 2>/dev/null | grep -q ":${PORT} "; then
  warn "Port ${PORT} is already in use. Run './run-dev.sh --stop' first, or change LISTEN_ADDR."
  exit 1
fi

# Sanity-check required vars up front — better error than the Go fatal log.
for var in GCS_BUCKET LARAVEL_WEBHOOK_URL WEBHOOK_SECRET TOKEN_SECRET; do
  if [[ -z "${!var:-}" ]]; then
    die "Missing required env var: $var (check $ENV_FILE)"
  fi
done

# Ensure scratch dir exists and is writable.
SCRATCH_DIR="${SCRATCH_DIR:-/tmp/aetherai-video-scratch}"
mkdir -p "$SCRATCH_DIR" || die "Cannot create $SCRATCH_DIR"

# Verify ffmpeg is on PATH (unless FFMPEG_PATH was overridden).
FFMPEG_BIN="${FFMPEG_PATH:-ffmpeg}"
if ! command -v "$FFMPEG_BIN" >/dev/null 2>&1; then
  die "ffmpeg not found (set FFMPEG_PATH or install it: sudo apt install ffmpeg)"
fi

log "env:       $ENV_FILE"
log "listen:    $LISTEN_ADDR"
log "scratch:   $SCRATCH_DIR"
log "gcs:       $GCS_BUCKET"
log "workers:   ${WORKER_COUNT:-auto}"
log "webhook:   $LARAVEL_WEBHOOK_URL"

if [[ "${1:-}" == "--build" ]]; then
  log "Building ./bin/server"
  mkdir -p bin
  go build -o bin/server ./cmd/server
  log "Starting ./bin/server"
  exec ./bin/server
else
  log "Starting via 'go run' (Ctrl+C to stop)"
  exec go run ./cmd/server
fi
