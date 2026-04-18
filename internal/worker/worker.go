package worker

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aetherai/video-service/internal/config"
	"github.com/aetherai/video-service/internal/storage"
	"github.com/aetherai/video-service/internal/transcode"
	"github.com/aetherai/video-service/internal/webhook"
)

type Job struct {
	UploadID    string
	Context     string
	FileName    string
	MimeType    string
	FileSize    int64
	TotalChunks int
	ScratchDir  string
}

type Pool struct {
	cfg    *config.Config
	gcs    *storage.GCSClient
	wh     *webhook.Client
	queue  chan Job
	wg     sync.WaitGroup
	cancel context.CancelFunc
}

func NewPool(cfg *config.Config, gcs *storage.GCSClient, wh *webhook.Client) *Pool {
	return &Pool{
		cfg:   cfg,
		gcs:   gcs,
		wh:    wh,
		queue: make(chan Job, 128),
	}
}

func (p *Pool) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	p.cancel = cancel
	for i := 0; i < p.cfg.WorkerCount; i++ {
		p.wg.Add(1)
		go p.worker(ctx, i)
	}
	log.Printf("worker pool started with %d workers", p.cfg.WorkerCount)
}

func (p *Pool) Stop() {
	if p.cancel != nil {
		p.cancel()
	}
	close(p.queue)
	p.wg.Wait()
}

func (p *Pool) Enqueue(job Job) error {
	select {
	case p.queue <- job:
		return nil
	default:
		return fmt.Errorf("queue full")
	}
}

func (p *Pool) worker(ctx context.Context, id int) {
	defer p.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job, ok := <-p.queue:
			if !ok {
				return
			}
			p.process(ctx, job)
		}
	}
}

func (p *Pool) process(ctx context.Context, job Job) {
	start := time.Now()
	log.Printf("[%s] processing", job.UploadID)
	defer os.RemoveAll(job.ScratchDir)

	assembled := filepath.Join(job.ScratchDir, "assembled.bin")
	if err := assembleChunks(job, assembled); err != nil {
		p.fail(job, "assemble", err)
		return
	}

	originalSize, _ := fileSize(assembled)

	output := filepath.Join(job.ScratchDir, "output.webm")
	result, transErr := transcode.Transcode(ctx, p.cfg.FFmpegPath, assembled, output)
	if transErr != nil {
		// Keep the original as fallback; the transcode helper already points Result at inputPath.
		log.Printf("[%s] transcode failed, uploading original: %v", job.UploadID, transErr)
	}

	// If we fell back to the original, preserve its mime type; otherwise use the transcoder's output mime.
	outputMime := result.OutputMime
	if outputMime == "" {
		outputMime = job.MimeType
	}

	objectPath := gcsObjectPath(job, result.Optimized)
	gcsURL, err := p.gcs.Upload(ctx, result.OutputPath, objectPath, outputMime)
	if err != nil {
		p.fail(job, "gcs", err)
		return
	}

	duration := transcode.Duration(ctx, p.cfg.FFprobePath, result.OutputPath)

	payload := webhook.Payload{
		UploadID:        job.UploadID,
		Status:          "ready",
		GCSPath:         gcsURL,
		MimeType:        outputMime,
		Optimized:       result.Optimized,
		OriginalSize:    originalSize,
		OptimizedSize:   result.Size,
		DurationSeconds: duration,
	}
	if err := p.wh.Send(payload); err != nil {
		log.Printf("[%s] webhook exhausted retries: %v", job.UploadID, err)
	}

	log.Printf("[%s] done in %s (optimized=%v, %d -> %d bytes)",
		job.UploadID, time.Since(start), result.Optimized, originalSize, result.Size)
}

func (p *Pool) fail(job Job, stage string, err error) {
	log.Printf("[%s] failed at %s: %v", job.UploadID, stage, err)
	_ = p.wh.Send(webhook.Payload{
		UploadID: job.UploadID,
		Status:   "failed",
		Error:    fmt.Sprintf("%s: %s", stage, err.Error()),
	})
}

func assembleChunks(job Job, outputPath string) error {
	out, err := os.Create(outputPath)
	if err != nil {
		return err
	}
	defer out.Close()

	for i := 0; i < job.TotalChunks; i++ {
		chunkPath := filepath.Join(job.ScratchDir, fmt.Sprintf("chunk_%d", i))
		f, err := os.Open(chunkPath)
		if err != nil {
			return fmt.Errorf("missing chunk %d: %w", i, err)
		}
		if _, err := io.Copy(out, f); err != nil {
			f.Close()
			return fmt.Errorf("copy chunk %d: %w", i, err)
		}
		f.Close()
	}
	return nil
}

func fileSize(p string) (int64, error) {
	s, err := os.Stat(p)
	if err != nil {
		return 0, err
	}
	return s.Size(), nil
}

func gcsObjectPath(job Job, optimized bool) string {
	folder := "chat/videos"
	if job.Context == "social_post" {
		folder = "social/videos"
	}
	if optimized {
		return fmt.Sprintf("%s/%s.webm", folder, job.UploadID)
	}
	// Fallback path preserves the original container so browsers play it correctly.
	origExt := filepath.Ext(job.FileName)
	if origExt == "" {
		origExt = ".mp4"
	}
	return fmt.Sprintf("%s/%s-orig%s", folder, job.UploadID, origExt)
}
