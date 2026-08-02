// Package totp implements RFC 6238 time-based one-time passwords using SHA-1
// and the standard six-digit, 30-second step.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const periodSeconds = 30

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a random 160-bit base32 secret for an enrollment.
func NewSecret() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate totp secret: %w", err)
	}
	return encoding.EncodeToString(raw), nil
}

// Code returns the six-digit code for secret at the given instant.
func Code(secret string, at time.Time) (string, error) {
	key, err := encoding.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", fmt.Errorf("decode totp secret: %w", err)
	}
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], uint64(at.Unix()/periodSeconds))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(message[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset])&0x7f)<<24 |
		uint32(sum[offset+1])<<16 |
		uint32(sum[offset+2])<<8 |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", code%1_000_000), nil
}

// Verify reports whether code matches secret within ±window time steps.
func Verify(secret, code string, at time.Time, window int) (bool, error) {
	for step := -window; step <= window; step++ {
		current, err := Code(secret, at.Add(time.Duration(step)*periodSeconds*time.Second))
		if err != nil {
			return false, err
		}
		if hmac.Equal([]byte(current), []byte(strings.TrimSpace(code))) {
			return true, nil
		}
	}
	return false, nil
}

// URI returns the otpauth:// enrollment URI for authenticator apps.
func URI(issuer, account, secret string) string {
	query := url.Values{}
	query.Set("secret", secret)
	query.Set("issuer", issuer)
	query.Set("algorithm", "SHA1")
	query.Set("digits", "6")
	query.Set("period", "30")
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + query.Encode()
}
