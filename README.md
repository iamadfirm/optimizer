# AetherAI Video Service

Go microservice that receives chunked video uploads from the browser, transcodes
to H.264 MP4 with a bitrate cap, pushes to Google Cloud Storage, and webhooks
back to the Laravel app.

## What it does

1. Accepts a signed HMAC upload token from the browser (minted by Laravel at
   `POST /api/v1/media/video-upload/token`).
2. Streams chunks from the browser directly to scratch disk (Laravel never
   sees the bytes).
3. Assembles, runs `ffmpeg -c:v libx264 -crf 23 -maxrate 2M -movflags +faststart`.
4. Uploads the optimized MP4 to GCS at `social/videos/{uuid}.mp4` or
   `chat/videos/{uuid}.mp4`.
5. POSTs an HMAC-signed webhook to `POST /api/v1/webhooks/video-processed` so
   Laravel can flip the Post/Message from `processing` → `ready`.

If `ffmpeg` fails on a weird codec, the original bytes are uploaded instead
and the webhook reports `optimized=false` so the user never loses the upload.

## Endpoints

All endpoints (except `/healthz`) require `Authorization: Bearer <token>`.

| Method | Path                        | Notes                                     |
|--------|-----------------------------|-------------------------------------------|
| POST   | `/upload/initiate`          | Start a session. Body includes `upload_id`, `total_chunks`. |
| POST   | `/upload/{id}/chunk`        | Multipart: `chunk` (file), `chunk_number`. |
| POST   | `/upload/{id}/complete`     | Enqueue the transcode job. Returns 202.   |
| POST   | `/upload/{id}/abort`        | Drop the scratch dir.                     |
| GET    | `/healthz`                  | Liveness probe.                           |

## Deploying on a VPS

Tested on Ubuntu 22.04 / 24.04 LTS and Debian 12.

```bash
# On the VPS — first time
sudo apt-get update && sudo apt-get install -y git
sudo mkdir -p /opt/src && cd /opt/src
sudo git clone <your-repo-url> aetherai
cd aetherai/video-service
sudo ./deploy.sh --domain=video.xenthar.ai --email=you@example.com
```

First run will:
- install `ffmpeg`, `nginx`, `certbot`, Go, `ufw`;
- create the `aetherai-video` system user;
- create `/etc/aetherai-video/env` from the template and **exit**.

Then:
1. Edit `/etc/aetherai-video/env` — set `GCS_BUCKET`, `TOKEN_SECRET`,
   `WEBHOOK_SECRET`, `LARAVEL_WEBHOOK_URL`, `ALLOWED_ORIGINS`.
2. Copy your GCS service-account JSON to `/etc/aetherai-video/gcs-key.json`.
3. Point DNS `video.xenthar.ai` → this VPS.
4. Run `sudo ./deploy.sh` again — it builds, installs systemd + nginx,
   requests the TLS cert, and starts the service.

### Updating later

SSH back in and run the script again. Safe to re-run any time:

```bash
cd /opt/src/aetherai && sudo git pull
cd video-service && sudo ./deploy.sh
```

Steps already satisfied are skipped; only the new binary gets swapped in and
systemd restarts the service.

### Flags

| Flag | Purpose |
|------|---------|
| `--domain=<fqdn>` | Public hostname for nginx + TLS. |
| `--email=<addr>`  | Contact email for Let's Encrypt. |
| `--skip-tls`      | Skip certbot (useful before DNS propagates). |

### Environment variables matching Laravel

The service and Laravel share two HMAC secrets:

| Laravel `.env`                     | Go `env` file    |
|------------------------------------|------------------|
| `VIDEO_SERVICE_TOKEN_SECRET`       | `TOKEN_SECRET`   |
| `VIDEO_SERVICE_WEBHOOK_SECRET`     | `WEBHOOK_SECRET` |
| `VIDEO_SERVICE_PUBLIC_URL`         | — (points at this VPS) |

Both secrets must match exactly.

## Running locally for development

You'll run three processes side-by-side: the Go service, the Laravel backend,
and the Vite dev server. They all talk to each other over `localhost`.

### 1. Generate two shared HMAC secrets

Use anything random and long. Both Laravel and Go need the **exact same
values**, so generate once and paste into both configs:

```bash
# Run this twice — once for each secret
openssl rand -hex 32
```

### 2. Point Laravel at the Go service

Add to the Laravel app's `.env` (at the repo root):

```ini
VIDEO_SERVICE_PUBLIC_URL=http://localhost:8080
VIDEO_SERVICE_INTERNAL_URL=http://localhost:8080
VIDEO_SERVICE_TOKEN_SECRET=<first-secret-from-step-1>
VIDEO_SERVICE_WEBHOOK_SECRET=<second-secret-from-step-1>
VIDEO_SERVICE_TOKEN_TTL_MINUTES=15
VIDEO_SERVICE_WEBHOOK_TOLERANCE=300
```

Then clear the config cache:

```bash
php artisan config:clear
```

### 3. Configure the Go service

```bash
cd video-service
cp .env.example .env
```

Edit `video-service/.env` for local use:

```ini
LISTEN_ADDR=127.0.0.1:8080

# Match whichever origin serves the frontend.
# With `composer dev`, Vite runs on http://localhost:5173.
# If you load the built SPA through `php artisan serve` instead, use :8000.
ALLOWED_ORIGINS=http://localhost:5173,http://localhost:8000

SCRATCH_DIR=/tmp/aetherai-video-scratch

# Reuse the same GCS credentials your Laravel app already uses.
GCS_BUCKET=<your-test-bucket>
GCS_KEY_FILE=<absolute-path-to-your-gcs-key.json>

# Point back at your local Laravel — default Artisan serve port is 8000.
LARAVEL_WEBHOOK_URL=http://localhost:8000/api/v1/webhooks/video-processed

# MUST match the Laravel .env values from step 2.
TOKEN_SECRET=<first-secret-from-step-1>
WEBHOOK_SECRET=<second-secret-from-step-1>

WORKER_COUNT=2
FFMPEG_PATH=ffmpeg
FFPROBE_PATH=ffprobe
```

Make sure `ffmpeg` is installed locally:

```bash
# Ubuntu / Debian
sudo apt-get install -y ffmpeg
# macOS
brew install ffmpeg
```

### 4. Start the three processes

**Terminal A — Laravel + Vite + queue (everything else):**
```bash
composer dev
```

**Terminal B — Go video service:**
```bash
cd video-service
set -a; source .env; set +a
go run ./cmd/server
# Should log: "video service listening on 127.0.0.1:8080 (workers=2, ...)"
```

**Terminal C — health check:**
```bash
curl http://localhost:8080/healthz   # → ok
```

### 5. Try it end-to-end

1. Open the Vite dev URL (e.g. `http://localhost:5173`) and log in.
2. Create a post and attach a short video.
3. In Terminal B you'll see logs like `[<uuid>] processing`, then the ffmpeg
   output, then `[<uuid>] done in 12.3s (optimized=true, ...)`.
4. Laravel receives the webhook and flips the post from `processing` → `ready`.
5. The feed polling picks it up and swaps the placeholder for the video.

### Local testing without GCS credentials

If you don't have a GCS test bucket yet, use the `fake-gcs-server` Docker
emulator — no Google auth needed:

```bash
docker run -d --name fake-gcs -p 4443:4443 \
    fsouza/fake-gcs-server:latest -scheme http -public-host localhost:4443

# Tell the Go GCS client to use the emulator instead of real google APIs:
export STORAGE_EMULATOR_HOST=http://localhost:4443
export GCS_BUCKET=test-bucket

# Pre-create the bucket so uploads succeed:
curl -X POST -H "Content-Type: application/json" \
  -d '{"name":"test-bucket"}' http://localhost:4443/storage/v1/b

# Leave GCS_KEY_FILE unset in video-service/.env; emulator ignores auth.
go run ./cmd/server
```

Uploaded objects appear at `http://localhost:4443/storage/v1/b/test-bucket/o`.

### Common local gotchas

- **CORS error in the browser.** Add the exact origin your SPA is served
  from to `ALLOWED_ORIGINS` (scheme + host + port, no trailing slash) and
  restart the Go service.
- **`Video service is not configured` from Laravel.** The three
  `VIDEO_SERVICE_*` env vars weren't loaded. Run `php artisan config:clear`
  after editing `.env`.
- **Webhook signature rejected.** `TOKEN_SECRET` and `WEBHOOK_SECRET` in
  `video-service/.env` must exactly match `VIDEO_SERVICE_TOKEN_SECRET` and
  `VIDEO_SERVICE_WEBHOOK_SECRET` in Laravel's `.env`. No whitespace, no
  quotes.
- **Go service can't reach Laravel.** If you're running Laravel through a
  subdomain tunnel or behind Nginx locally, update `LARAVEL_WEBHOOK_URL`.
- **Post stuck in `processing`.** `tail -f storage/logs/laravel.log` on the
  Laravel side — webhook errors show up there.

## Logs

```bash
sudo journalctl -u aetherai-video -f
```

## Uninstalling

```bash
sudo systemctl stop aetherai-video
sudo systemctl disable aetherai-video
sudo rm /etc/systemd/system/aetherai-video.service
sudo rm -rf /opt/aetherai-video /var/lib/aetherai-video /etc/aetherai-video
sudo rm /etc/nginx/sites-enabled/aetherai-video /etc/nginx/sites-available/aetherai-video
sudo userdel aetherai-video
sudo systemctl daemon-reload
sudo systemctl reload nginx
```
