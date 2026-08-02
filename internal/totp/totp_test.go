package totp

import (
	"strings"
	"testing"
	"time"
)

func TestCodeMatchesRFC6238SHA1Vectors(t *testing.T) {
	// RFC 6238 Appendix B test secret "12345678901234567890".
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	vectors := []struct {
		at   time.Time
		want string
	}{
		{time.Unix(59, 0), "287082"},
		{time.Unix(1111111109, 0), "081804"},
		{time.Unix(1111111111, 0), "050471"},
		{time.Unix(1234567890, 0), "005924"},
		{time.Unix(2000000000, 0), "279037"},
		{time.Unix(20000000000, 0), "353130"},
	}
	for _, vector := range vectors {
		got, err := Code(secret, vector.at)
		if err != nil || got != vector.want {
			t.Fatalf("Code(%v) = %q, %v, want %q", vector.at, got, err, vector.want)
		}
	}
}

func TestVerifyAcceptsWindowedCodes(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	code, err := Code(secret, at)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := Verify(secret, code, at, 1); err != nil || !ok {
		t.Fatalf("Verify current code = %t, %v", ok, err)
	}
	old, err := Code(secret, at.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := Verify(secret, old, at, 2); err != nil || !ok {
		t.Fatalf("Verify two-step-old code = %t, %v", ok, err)
	}
	if ok, err := Verify(secret, "000000", at, 1); err != nil || ok {
		t.Fatalf("Verify wrong code = %t, %v, want false", ok, err)
	}
}

func TestNewSecretIsBase32AndUnique(t *testing.T) {
	first, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 32 || strings.ToUpper(first) != first || strings.Contains(first, "=") {
		t.Fatalf("secret = %q, want 32 uppercase unpadded base32 characters", first)
	}
	if first == second {
		t.Fatal("two generated secrets are identical")
	}
}

func TestURIEncodesEnrollmentDetails(t *testing.T) {
	uri := URI("mailcrate.dev", "admin", "SECRETVALUE")
	for _, part := range []string{
		"otpauth://totp/mailcrate.dev:admin",
		"secret=SECRETVALUE",
		"issuer=mailcrate.dev",
		"algorithm=SHA1",
		"digits=6",
		"period=30",
	} {
		if !strings.Contains(uri, part) {
			t.Fatalf("URI %q missing %q", uri, part)
		}
	}
}
