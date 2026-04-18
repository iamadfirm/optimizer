package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

// signClaims replicates Laravel's VideoUploadTokenService::signClaims so we can
// round-trip a token and verify the scheme matches byte-for-byte.
func signClaims(c Claims, secret string) string {
	raw, _ := json.Marshal(c)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig
}

func TestVerifyToken_RoundTrip(t *testing.T) {
	secret := "shared-hmac-secret"
	claims := Claims{
		UploadID: "11111111-2222-3333-4444-555555555555",
		UserUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		Context:  "social_post",
		Mime:     "video/mp4",
		MaxSize:  50 * 1024 * 1024,
		Exp:      time.Now().Add(10 * time.Minute).Unix(),
	}
	token := signClaims(claims, secret)

	got, err := VerifyToken(token, secret)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got.UploadID != claims.UploadID {
		t.Errorf("UploadID mismatch: got %q want %q", got.UploadID, claims.UploadID)
	}
	if got.Context != claims.Context {
		t.Errorf("Context mismatch")
	}
}

func TestVerifyToken_BadSignature(t *testing.T) {
	claims := Claims{UploadID: "x", Exp: time.Now().Add(time.Minute).Unix()}
	token := signClaims(claims, "one-secret")
	if _, err := VerifyToken(token, "other-secret"); err == nil {
		t.Fatal("expected invalid signature error")
	}
}

func TestVerifyToken_Expired(t *testing.T) {
	claims := Claims{UploadID: "x", Exp: time.Now().Add(-time.Second).Unix()}
	token := signClaims(claims, "s")
	if _, err := VerifyToken(token, "s"); err == nil {
		t.Fatal("expected expired error")
	}
}

func TestVerifyToken_Malformed(t *testing.T) {
	if _, err := VerifyToken("not.a.token", "s"); err == nil {
		t.Fatal("expected malformed error")
	}
	if _, err := VerifyToken("abc", "s"); err == nil {
		t.Fatal("expected malformed error")
	}
}

// TestVerifyToken_LaravelProduced pins the exact byte encoding we expect from
// Laravel's VideoUploadTokenService. If either side's signing changes and the
// schemes diverge, this test fails.
func TestVerifyToken_LaravelProduced(t *testing.T) {
	// Token minted by a PHP script using the same HMAC scheme as Laravel:
	//   payload = base64url(json_encode($claims))
	//   signature = base64url(hmac_sha256(payload, $secret))
	//   token = "{payload}.{signature}"
	const secret = "cross-lang-secret"
	const token = "eyJ1cGxvYWRfaWQiOiJhYWFhIiwidXNlcl91dWlkIjoiYmJiYiIsImNvbnRleHQiOiJzb2NpYWxfcG9zdCIsIm1pbWUiOiJ2aWRlb1wvbXA0IiwibWF4X3NpemUiOjEwMDAsImV4cCI6OTk5OTk5OTk5OX0.OFz0hdgS8GmUkSSPczyt5JJ8_2p06nzOoOWjsmPOAj4"

	got, err := VerifyToken(token, secret)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got.UploadID != "aaaa" {
		t.Errorf("UploadID: got %q want aaaa", got.UploadID)
	}
	if got.Context != "social_post" {
		t.Errorf("Context: got %q want social_post", got.Context)
	}
	if got.Mime != "video/mp4" {
		t.Errorf("Mime: got %q want video/mp4", got.Mime)
	}
	if got.MaxSize != 1000 {
		t.Errorf("MaxSize: got %d want 1000", got.MaxSize)
	}
}
