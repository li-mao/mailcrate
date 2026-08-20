// Package totp 使用 SHA-1 与标准六位、30 秒步长实现 RFC 6238 基于时间的
// 一次性密码。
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

// NewSecret 返回用于绑定的随机 160 位 base32 密钥。
func NewSecret() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate totp secret: %w", err)
	}
	return encoding.EncodeToString(raw), nil
}

// Code 返回 secret 在给定时刻对应的六位验证码。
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

// Verify 报告 code 是否在 ±window 个时间步内与 secret 匹配。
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

// URI 返回供身份验证器应用使用的 otpauth:// 绑定 URI。
func URI(issuer, account, secret string) string {
	query := url.Values{}
	query.Set("secret", secret)
	query.Set("issuer", issuer)
	query.Set("algorithm", "SHA1")
	query.Set("digits", "6")
	query.Set("period", "30")
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + query.Encode()
}
