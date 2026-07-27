package domain

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonVersion     = 19
	argonMemoryKiB   = 64 * 1024
	argonIterations  = 3
	argonParallelism = 2
	saltLength       = 16
	hashLength       = 32

	maxMemoryKiB   = 128 * 1024
	maxIterations  = 10
	maxParallelism = 16
)

// Generate returns bytes of cryptographically secure randomness encoded as raw
// URL-safe base64. It is suitable for passwords, session tokens, and other
// caller-visible secrets; callers must store only a hash when persistence is
// required.
func Generate(bytes int) (string, error) {
	if bytes <= 0 {
		return "", errors.New("password: random byte count must be positive")
	}
	random := make([]byte, bytes)
	if _, err := rand.Read(random); err != nil {
		return "", errors.New("password: random source unavailable")
	}
	return base64.RawURLEncoding.EncodeToString(random), nil
}

// Hash derives a self-describing Argon2id password hash. The encoded value
// contains the parameters, salt, and derived key but never the plaintext.
func Hash(password string) (string, error) {
	salt := make([]byte, saltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", errors.New("password: random source unavailable")
	}
	hash := argon2.IDKey([]byte(password), salt, argonIterations, argonMemoryKiB, argonParallelism, hashLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argonVersion,
		argonMemoryKiB,
		argonIterations,
		argonParallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// Verify returns whether candidate is the password that produced encoded. A
// malformed or unsafe encoded value never verifies.
func Verify(encoded, candidate string) bool {
	parameters, salt, expected, ok := parseHash(encoded)
	if !ok {
		return false
	}
	actual := argon2.IDKey([]byte(candidate), salt, parameters.iterations, parameters.memoryKiB, parameters.parallelism, uint32(len(expected)))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

type argonParameters struct {
	memoryKiB   uint32
	iterations  uint32
	parallelism uint8
}

func parseHash(encoded string) (argonParameters, []byte, []byte, bool) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return argonParameters{}, nil, nil, false
	}

	parameters, ok := parseParameters(parts[3])
	if !ok {
		return argonParameters{}, nil, nil, false
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) < saltLength || len(salt) > 64 {
		return argonParameters{}, nil, nil, false
	}
	hash, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(hash) < 16 || len(hash) > 64 {
		return argonParameters{}, nil, nil, false
	}
	return parameters, salt, hash, true
}

func parseParameters(encoded string) (argonParameters, bool) {
	parts := strings.Split(encoded, ",")
	if len(parts) != 3 {
		return argonParameters{}, false
	}
	memory, ok := parsePositiveUint32(parts[0], "m=", maxMemoryKiB)
	if !ok {
		return argonParameters{}, false
	}
	iterations, ok := parsePositiveUint32(parts[1], "t=", maxIterations)
	if !ok {
		return argonParameters{}, false
	}
	parallelism, ok := parsePositiveUint32(parts[2], "p=", maxParallelism)
	if !ok {
		return argonParameters{}, false
	}
	return argonParameters{memoryKiB: memory, iterations: iterations, parallelism: uint8(parallelism)}, true
}

func parsePositiveUint32(value, prefix string, maximum uint32) (uint32, bool) {
	if !strings.HasPrefix(value, prefix) {
		return 0, false
	}
	parsed, err := strconv.ParseUint(strings.TrimPrefix(value, prefix), 10, 32)
	if err != nil || parsed == 0 || parsed > uint64(maximum) {
		return 0, false
	}
	return uint32(parsed), true
}
