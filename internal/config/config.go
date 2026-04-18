package config

import (
	"log"
	"os"
	"runtime"
	"strconv"
	"strings"
)

type Config struct {
	ListenAddr     string
	ScratchDir     string
	GCSBucket      string
	GCSKeyFile     string
	WebhookURL     string
	WebhookSecret  string
	TokenSecret    string
	WorkerCount    int
	MaxChunkBytes  int64
	AllowedOrigins []string
	FFmpegPath     string
	FFprobePath    string
}

func Load() *Config {
	workerDefault := runtime.NumCPU() - 1
	if workerDefault < 1 {
		workerDefault = 1
	}

	return &Config{
		ListenAddr:     envOr("LISTEN_ADDR", ":8080"),
		ScratchDir:     envOr("SCRATCH_DIR", "/var/lib/aetherai-video/scratch"),
		GCSBucket:      envReq("GCS_BUCKET"),
		GCSKeyFile:     os.Getenv("GCS_KEY_FILE"),
		WebhookURL:     envReq("LARAVEL_WEBHOOK_URL"),
		WebhookSecret:  envReq("WEBHOOK_SECRET"),
		TokenSecret:    envReq("TOKEN_SECRET"),
		WorkerCount:    envInt("WORKER_COUNT", workerDefault),
		MaxChunkBytes:  int64(envInt("MAX_CHUNK_BYTES", 4*1024*1024)),
		AllowedOrigins: splitCSV(envOr("ALLOWED_ORIGINS", "*")),
		FFmpegPath:     envOr("FFMPEG_PATH", "ffmpeg"),
		FFprobePath:    envOr("FFPROBE_PATH", "ffprobe"),
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envReq(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatalf("required env var %s not set", k)
	}
	return v
}

func envInt(k string, d int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return d
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
