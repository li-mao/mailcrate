package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/limao/mailsendbox/internal/cache"
)

const (
	loginRateWindow    = 15 * time.Minute
	loginUsernameLimit = int64(10)
	loginIPLimit       = int64(30)
)

var errLoginRateLimited = errors.New("login rate limited")

func enforceLoginRateLimit(ctx context.Context, limiter cache.Cache, remoteAddress, username string) error {
	if limiter == nil {
		return fmt.Errorf("login rate limiter is unavailable")
	}
	ip, err := remoteIP(remoteAddress)
	if err != nil {
		return err
	}
	ipAttempts, err := limiter.Increment(ctx, loginIPKey(ip), loginRateWindow)
	if err != nil {
		return fmt.Errorf("increment login IP limit: %w", err)
	}
	if ipAttempts > loginIPLimit {
		return errLoginRateLimited
	}
	usernameAttempts, err := limiter.Increment(ctx, loginUsernameKey(username), loginRateWindow)
	if err != nil {
		return fmt.Errorf("increment login username limit: %w", err)
	}
	if usernameAttempts > loginUsernameLimit {
		return errLoginRateLimited
	}
	return nil
}

func remoteIP(remoteAddress string) (string, error) {
	addressPort, err := netip.ParseAddrPort(remoteAddress)
	if err == nil {
		if addressPort.Port() == 0 {
			return "", fmt.Errorf("request RemoteAddr contains an invalid port")
		}
		return addressPort.Addr().Unmap().String(), nil
	}
	address, addressErr := netip.ParseAddr(remoteAddress)
	if addressErr == nil {
		return address.Unmap().String(), nil
	}
	return "", fmt.Errorf("request RemoteAddr does not contain a valid IP address and port")
}

func loginIPKey(ip string) string {
	return "login:ip:" + digestRateLimitIdentity(ip)
}

func loginUsernameKey(username string) string {
	normalized := strings.ToLower(strings.TrimSpace(username))
	return "login:user:" + digestRateLimitIdentity(normalized)
}

func digestRateLimitIdentity(identity string) string {
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])
}
