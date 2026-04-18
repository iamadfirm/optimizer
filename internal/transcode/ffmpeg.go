package transcode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type Result struct {
	OutputPath string
	OutputMime string // "video/webm" on success; empty on fallback (caller should use the original's mime)
	Optimized  bool
	Size       int64
}

// Transcode re-encodes inputPath to VP9/Opus WebM at outputPath. VP9 typically
// gives 30-50% better compression than H.264 at equivalent perceptual quality,
// and all modern browsers (Chrome, Firefox, Edge, Safari 14+) play WebM natively.
//
// If transcoding fails OR the output is larger than the original, returns a
// Result pointing at inputPath with Optimized=false so callers can fall back.
func Transcode(ctx context.Context, ffmpegPath, inputPath, outputPath string) (*Result, error) {
	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", inputPath,
		// Video: VP9 constant-quality mode. CRF 32 is the sweet spot for social
		// web video; -b:v 0 disables the bitrate target so CRF drives quality.
		"-c:v", "libvpx-vp9",
		"-crf", "32",
		"-b:v", "0",
		"-row-mt", "1", // row-based multithreading — big speedup on multi-core
		"-tile-columns", "2",
		"-speed", "2", // 0=slowest/best, 5=realtime; 2 = medium, good for web
		"-pix_fmt", "yuv420p",
		"-vf", "scale='min(1280,iw)':-2",
		// Audio: Opus is the WebM-native codec; 96kbps is transparent for mixed content.
		"-c:a", "libopus",
		"-b:a", "96k",
		"-f", "webm",
		outputPath,
	)
	cmd.Stderr = os.Stderr

	inStat, _ := os.Stat(inputPath)
	var originalSize int64
	if inStat != nil {
		originalSize = inStat.Size()
	}

	if err := cmd.Run(); err != nil {
		return &Result{OutputPath: inputPath, Optimized: false, Size: originalSize}, fmt.Errorf("ffmpeg: %w", err)
	}

	outStat, err := os.Stat(outputPath)
	if err != nil {
		return &Result{OutputPath: inputPath, Optimized: false, Size: originalSize}, fmt.Errorf("stat output: %w", err)
	}

	if originalSize > 0 && outStat.Size() >= originalSize {
		return &Result{OutputPath: inputPath, Optimized: false, Size: originalSize}, nil
	}

	return &Result{OutputPath: outputPath, OutputMime: "video/webm", Optimized: true, Size: outStat.Size()}, nil
}

// Duration returns the integer seconds of a media file via ffprobe, or 0 on error.
func Duration(ctx context.Context, ffprobePath, inputPath string) int {
	cmd := exec.CommandContext(ctx, ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		inputPath,
	)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	raw := strings.TrimSpace(string(out))
	var seconds float64
	if _, err := fmt.Sscanf(raw, "%f", &seconds); err != nil {
		return 0
	}
	return int(seconds)
}
