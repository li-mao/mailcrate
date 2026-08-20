package domain

import (
	"encoding/base64"
	"strings"
	"testing"
)

// 该测试捕捉意外回归到明文存储，或校验器接受非生成哈希所用密码的候选值
// 的情况。
func TestHashNeverStoresPlaintextAndVerifies(t *testing.T) {
	const password = "correct horse battery staple"

	encoded, err := Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encoded, "correct horse") {
		t.Fatal("plaintext leaked into encoded password hash")
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=") {
		t.Fatalf("hash format = %q, want self-describing argon2id format", encoded)
	}
	if !Verify(encoded, password) {
		t.Fatal("correct password did not verify")
	}
	if Verify(encoded, "wrong password") {
		t.Fatal("wrong password was accepted")
	}
}

// 该测试捕捉令牌生成器返回可预测文本，或返回的熵与请求字节数不符的情况。
func TestGenerateReturnsURLSafeRandomBytes(t *testing.T) {
	first, err := Generate(32)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Generate(32)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("independent generated tokens were identical")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		t.Fatalf("token is not raw URL-safe base64: %v", err)
	}
	if len(decoded) != 32 {
		t.Fatalf("decoded token length = %d, want 32", len(decoded))
	}
}

// 该测试捕捉接受无意义的熵请求并静默返回不含随机字节的令牌的情况。
func TestGenerateRejectsNonPositiveByteCount(t *testing.T) {
	if _, err := Generate(0); err == nil {
		t.Fatal("Generate(0) succeeded")
	}
}

// 该测试捕捉把畸形持久化哈希当作有效密码的情况。
func TestVerifyRejectsMalformedEncoding(t *testing.T) {
	tests := []string{
		"$argon2id$v=19$m=1,t=1,p=1$not-base64$not-base64",
		"$argon2id$v=19$m=131073,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=1,t=11,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=1,t=1,p=17$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=1,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA$extra",
		"argon2id$v=19$m=1,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
	}
	for _, encoded := range tests {
		if Verify(encoded, "password") {
			t.Fatalf("malformed encoded hash %q was accepted", encoded)
		}
	}
}

// 该测试捕捉在拒绝超长持久化哈希之前，先解析攻击者控制的定界符字段数量
// 的情况。
func TestVerifyRejectsOversizedEncodingWithoutSegmentAllocation(t *testing.T) {
	encoded := strings.Repeat("$", 257)
	allocations := testing.AllocsPerRun(10, func() {
		if Verify(encoded, "password") {
			t.Fatal("oversized encoded hash was accepted")
		}
	})
	if allocations != 0 {
		t.Fatalf("Verify oversized encoding allocations = %v, want 0", allocations)
	}
}
