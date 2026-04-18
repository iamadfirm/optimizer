# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

A standalone Go microservice ("AetherAI video service") that sits next to a Laravel app. The browser uploads videos in chunks directly to this service; this service transcodes them, pushes to GCS, and webhooks Laravel back. Laravel never touches the bytes. Module path: `github.com/aetherai/video-service`.

## Common commands

```bash
# Local dev (loads ./.env, runs `go run ./cmd/server`)
./run-dev.sh
./run-dev.sh --build     # compile to ./bin/server and run that
./run-dev.sh --stop      # kill whatever is bound to $LISTEN_ADDR's port

# Without the wrapper (env must be exported yourself)
set -a; source .env; set +a
go run ./cmd/server

# Tests
go test ./...
go test ./internal/auth -run TestVerifyToken   # single test

# Build / vet
go build ./...
go vet ./...

# Production deploy on a VPS (idempotent; re-run for updates)
sudo ./deploy.sh --domain=<fqdn> --email=<addr>
sudo ./deploy.sh --skip-tls     # before DNS propagates
sudo journalctl -u aetherai-video -f
```

`ffmpeg` and `ffprobe` must be on PATH (or `FFMPEG_PATH`/`FFPROBE_PATH` set). `run-dev.sh` checks this and required env vars before starting.

## Architecture

Request flow end-to-end:

1. **Laravel mints an HMAC token** scoped to one upload (`upload_id`, `user_uuid`, `context`, `max_size`, expiry) using the shared `TOKEN_SECRET`. The browser sends that token as `Authorization: Bearer` on every call to this service.
2. **`internal/upload`** owns the HTTP surface (`/upload/initiate`, `/upload/{id}/chunk`, `/complete`, `/abort`). Every request re-verifies the token via `internal/auth` and checks `claims.UploadID == id` so a token for one upload can't drive another. Chunks are streamed to `<ScratchDir>/<upload_id>/chunk_N`. `Store` is an in-memory map of active sessions — **not persisted**: a restart drops all in-flight uploads.
3. **`/complete`** builds a `worker.Job`, enqueues it on the pool's buffered channel (capacity 128), and deletes the session from the handler's store. The scratch dir is now owned by the worker.
4. **`internal/worker`** pool (size = `WORKER_COUNT`, default `NumCPU()-1`) pulls jobs, concatenates `chunk_*` files into `assembled.bin`, calls `internal/transcode` (ffmpeg), uploads to GCS via `internal/storage`, and POSTs a signed webhook via `internal/webhook`. `scratchDir` is always `os.RemoveAll`'d on exit.
5. **Transcode fallback:** if ffmpeg errors, the worker uploads the original bytes instead and sets `optimized=false` in the webhook — users never lose their upload. `gcsObjectPath` in `worker.go` picks `social/videos/` vs `chat/videos/` based on `job.Context` ("social_post" → social), and picks the extension: optimized → `.webm`, fallback → preserves original extension with `-orig` suffix.

Note: The README describes MP4/H.264 output, but `worker.go` currently writes `.webm` for optimized output. When editing transcode behavior, check both `internal/transcode/ffmpeg.go` and `gcsObjectPath` in `internal/worker/worker.go` together.

### Shared secrets with Laravel

Two HMAC secrets must match byte-for-byte on both sides (no whitespace, no quotes):

| Laravel `.env`                  | Go env            | Purpose                            |
|---------------------------------|-------------------|------------------------------------|
| `VIDEO_SERVICE_TOKEN_SECRET`    | `TOKEN_SECRET`    | Signs the upload bearer tokens     |
| `VIDEO_SERVICE_WEBHOOK_SECRET`  | `WEBHOOK_SECRET`  | Signs the processed-webhook body   |

After editing Laravel's `.env`, run `php artisan config:clear`.

### Config

All config lives in `internal/config/config.go`. `envReq` means fatal on startup if missing: `GCS_BUCKET`, `LARAVEL_WEBHOOK_URL`, `WEBHOOK_SECRET`, `TOKEN_SECRET`. `GCS_KEY_FILE` is optional (leave unset when using `STORAGE_EMULATOR_HOST` for the `fake-gcs-server` emulator). `ALLOWED_ORIGINS` is a CSV; `*` means reflect any Origin.

### Deployment layout (what `deploy.sh` sets up)

- Binary: `/opt/aetherai-video/server`
- Env + GCS key: `/etc/aetherai-video/{env,gcs-key.json}`
- Scratch: `/var/lib/aetherai-video/scratch`
- systemd unit: `aetherai-video.service` (user `aetherai-video`)
- nginx vhost in `/etc/nginx/sites-available/aetherai-video`, TLS via certbot

The script is idempotent — safe to re-run for updates; only the binary is swapped and the unit restarted.
