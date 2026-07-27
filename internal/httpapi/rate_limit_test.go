package httpapi

import "testing"

func TestRemoteIPSupportsZonedIPv6(t *testing.T) {
	for _, test := range []struct {
		remoteAddress string
		want          string
	}{
		{remoteAddress: "192.0.2.1:1234", want: "192.0.2.1"},
		{remoteAddress: "[2001:db8::1]:443", want: "2001:db8::1"},
		{remoteAddress: "[fe80::1%eth0]:443", want: "fe80::1%eth0"},
	} {
		got, err := remoteIP(test.remoteAddress)
		if err != nil {
			t.Fatalf("remoteIP(%q) error: %v", test.remoteAddress, err)
		}
		if got != test.want {
			t.Fatalf("remoteIP(%q) = %q, want %q", test.remoteAddress, got, test.want)
		}
	}
}

func TestRemoteIPRejectsMalformedAddresses(t *testing.T) {
	for _, remoteAddress := range []string{
		"mail.example.com:443",
		"[fe80::1%]:443",
		"[fe80::1%eth0]",
		"192.0.2.1:not-a-port",
		"192.0.2.1:0",
	} {
		if got, err := remoteIP(remoteAddress); err == nil {
			t.Fatalf("remoteIP(%q) = %q, nil; want error", remoteAddress, got)
		}
	}
}
