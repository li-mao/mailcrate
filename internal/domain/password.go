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

	maxEncodedHashLength = 256
	maxParametersLength  = 32
	maxSaltEncodedLength = 86
	maxHashEncodedLength = 86
)

// Generate 返回以原始 URL 安全 base64 编码的密码学安全随机字节。适用于
// 密码、会话令牌及其他调用方可见的机密。调用方存储生成值时必须遵循各自
// 实体的持久化契约。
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

// Hash 生成自描述的 Argon2id 密码哈希。编码值包含参数、盐与派生密钥，但
// 绝不包含明文。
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

// Verify 返回 candidate 是否为生成 encoded 的密码。畸形或不安全的编码值
// 永远不会通过校验。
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
	if len(encoded) > maxEncodedHashLength {
		return argonParameters{}, nil, nil, false
	}
	rest, ok := strings.CutPrefix(encoded, "$argon2id$v=19$")
	if !ok {
		return argonParameters{}, nil, nil, false
	}
	encodedParameters, rest, ok := strings.Cut(rest, "$")
	if !ok || len(encodedParameters) == 0 || len(encodedParameters) > maxParametersLength {
		return argonParameters{}, nil, nil, false
	}
	encodedSalt, encodedHash, ok := strings.Cut(rest, "$")
	if !ok || len(encodedSalt) > maxSaltEncodedLength || len(encodedHash) > maxHashEncodedLength || strings.Contains(encodedHash, "$") {
		return argonParameters{}, nil, nil, false
	}

	parameters, ok := parseParameters(encodedParameters)
	if !ok {
		return argonParameters{}, nil, nil, false
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(encodedSalt)
	if err != nil || len(salt) < saltLength || len(salt) > 64 {
		return argonParameters{}, nil, nil, false
	}
	hash, err := base64.RawStdEncoding.Strict().DecodeString(encodedHash)
	if err != nil || len(hash) < 16 || len(hash) > 64 {
		return argonParameters{}, nil, nil, false
	}
	return parameters, salt, hash, true
}

func parseParameters(encoded string) (argonParameters, bool) {
	memoryValue, rest, ok := strings.Cut(encoded, ",")
	if !ok {
		return argonParameters{}, false
	}
	iterationsValue, parallelismValue, ok := strings.Cut(rest, ",")
	if !ok || strings.Contains(parallelismValue, ",") {
		return argonParameters{}, false
	}
	memory, ok := parsePositiveUint32(memoryValue, "m=", maxMemoryKiB)
	if !ok {
		return argonParameters{}, false
	}
	iterations, ok := parsePositiveUint32(iterationsValue, "t=", maxIterations)
	if !ok {
		return argonParameters{}, false
	}
	parallelism, ok := parsePositiveUint32(parallelismValue, "p=", maxParallelism)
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
