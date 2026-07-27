package domain

import (
	"encoding/base64"
	"strings"
	"testing"
)

// This catches an accidental regression to plaintext storage or a verifier
// that accepts a candidate other than the password used to make the hash.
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

// This catches a token generator that returns predictable text or the wrong
// amount of entropy for the requested byte count.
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

// This catches accepting a nonsensical entropy request and silently returning
// a token with no random bytes.
func TestGenerateRejectsNonPositiveByteCount(t *testing.T) {
	if _, err := Generate(0); err == nil {
		t.Fatal("Generate(0) succeeded")
	}
}

// This catches malformed persisted hashes being treated as valid passwords.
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

// This catches parsing an attacker-controlled number of delimiter-separated
// fields before rejecting an oversized persisted hash.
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
