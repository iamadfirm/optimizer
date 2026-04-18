package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Claims mirrors the payload signed by Laravel's VideoUploadTokenService.
type Claims struct {
	UploadID string `json:"upload_id"`
	UserUUID string `json:"user_uuid"`
	Context  string `json:"context"`
	Mime     string `json:"mime"`
	MaxSize  int64  `json:"max_size"`
	Exp      int64  `json:"exp"`
}

// VerifyToken validates a {payload}.{signature} upload token using the shared
// HMAC-SHA256 secret. Returns the decoded Claims on success.
func VerifyToken(token, secret string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, errors.New("malformed token")
	}
	payload, signature := parts[0], parts[1]

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return nil, errors.New("invalid signature")
	}

	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, errors.New("invalid base64 payload")
	}

	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("invalid json payload")
	}

	if c.Exp < time.Now().Unix() {
		return nil, errors.New("token expired")
	}
	return &c, nil
}
