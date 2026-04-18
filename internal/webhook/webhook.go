package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/aetherai/video-service/internal/config"
)

type Client struct {
	cfg  *config.Config
	http *http.Client
}

func New(cfg *config.Config) *Client {
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: 30 * time.Second},
	}
}

type Payload struct {
	UploadID        string `json:"upload_id"`
	Status          string `json:"status"`
	GCSPath         string `json:"gcs_path,omitempty"`
	MimeType        string `json:"mime_type,omitempty"`
	Optimized       bool   `json:"optimized"`
	OriginalSize    int64  `json:"original_size,omitempty"`
	OptimizedSize   int64  `json:"optimized_size,omitempty"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Retry backoffs mirror the plan: 5s, 30s, 2m, 10m, 1h.
var backoffs = []time.Duration{
	5 * time.Second,
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
	1 * time.Hour,
}

// Send delivers the webhook to Laravel with retries. Returns the last error if
// all attempts fail; the caller should log and move on.
func (c *Client) Send(p Payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}

	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			time.Sleep(backoffs[attempt-1])
		}
		if err := c.deliver(body); err == nil {
			return nil
		} else {
			log.Printf("webhook attempt %d failed for %s: %v", attempt+1, p.UploadID, err)
			lastErr = err
		}
	}
	return fmt.Errorf("webhook delivery exhausted retries: %w", lastErr)
}

func (c *Client) deliver(body []byte) error {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(c.cfg.WebhookSecret))
	mac.Write([]byte(timestamp + "." + string(body)))
	signature := hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequest(http.MethodPost, c.cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature", signature)
	req.Header.Set("X-Timestamp", timestamp)

	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	b, _ := io.ReadAll(res.Body)
	return fmt.Errorf("http %d: %s", res.StatusCode, b)
}
