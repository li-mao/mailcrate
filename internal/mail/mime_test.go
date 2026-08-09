package mail

import (
	"context"
	"errors"
	"testing"
)

func deliverMIME(t *testing.T, raw string) error {
	t.Helper()
	repository := deliverAccounts()
	repository.quota = trialQuota()
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)
	return service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test"}, []byte(raw))
}

func TestDeliverAcceptsMultipartAlternative(t *testing.T) {
	raw := "Content-Type: multipart/alternative; boundary=alt\r\n" +
		"\r\n" +
		"--alt\r\nContent-Type: text/plain\r\n\r\nplain body\r\n" +
		"--alt\r\nContent-Type: text/html\r\n\r\n<p>html body</p>\r\n" +
		"--alt--\r\n"
	if err := deliverMIME(t, raw); err != nil {
		t.Fatalf("multipart/alternative rejected: %v", err)
	}
}

func TestDeliverAcceptsMultipartMixedWithoutAttachments(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=mix\r\n" +
		"\r\n" +
		"--mix\r\nContent-Type: text/plain\r\n\r\none\r\n" +
		"--mix\r\nContent-Type: text/html\r\n\r\ntwo\r\n" +
		"--mix--\r\n"
	if err := deliverMIME(t, raw); err != nil {
		t.Fatalf("multipart/mixed without attachments rejected: %v", err)
	}
}

func TestDeliverAcceptsInlineImages(t *testing.T) {
	raw := "Content-Type: multipart/related; boundary=rel\r\n" +
		"\r\n" +
		"--rel\r\nContent-Type: text/html\r\n\r\n<p>html</p>\r\n" +
		"--rel\r\nContent-Type: image/png\r\nContent-Disposition: inline\r\n\r\nPNGDATA\r\n" +
		"--rel--\r\n"
	if err := deliverMIME(t, raw); err != nil {
		t.Fatalf("inline image rejected: %v", err)
	}
}

func TestDeliverRejectsAttachmentDisposition(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=mix\r\n" +
		"\r\n" +
		"--mix\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		"--mix\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"doc.pdf\"\r\n\r\nPDFDATA\r\n" +
		"--mix--\r\n"
	if err := deliverMIME(t, raw); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("attachment disposition error = %v, want invalid message", err)
	}
}

func TestDeliverRejectsAttachmentViaNameParameter(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=mix\r\n" +
		"\r\n" +
		"--mix\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		"--mix\r\nContent-Type: application/octet-stream; name=\"data.bin\"\r\n\r\nBIN\r\n" +
		"--mix--\r\n"
	if err := deliverMIME(t, raw); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("name parameter error = %v, want invalid message", err)
	}
}

func TestDeliverRejectsAttachmentOnSinglePartMessage(t *testing.T) {
	raw := "Content-Type: text/plain\r\nContent-Disposition: attachment; filename=\"note.txt\"\r\n\r\nhello"
	if err := deliverMIME(t, raw); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("single-part attachment error = %v, want invalid message", err)
	}
}

func TestDeliverRejectsAttachmentInsideNestedMultipart(t *testing.T) {
	raw := "Content-Type: multipart/alternative; boundary=alt\r\n" +
		"\r\n" +
		"--alt\r\nContent-Type: text/plain\r\n\r\nplain\r\n" +
		"--alt\r\nContent-Type: multipart/mixed; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Type: text/plain\r\n\r\ninner body\r\n" +
		"--inner\r\nContent-Type: image/png\r\nContent-Disposition: attachment; filename=\"x.png\"\r\n\r\nPNG\r\n" +
		"--inner--\r\n" +
		"--alt--\r\n"
	if err := deliverMIME(t, raw); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("nested attachment error = %v, want invalid message", err)
	}
}

func TestDeliverRejectsMultipartWithoutBoundary(t *testing.T) {
	raw := "Content-Type: multipart/alternative\r\n\r\nplain body"
	if err := deliverMIME(t, raw); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("boundary-less multipart error = %v, want invalid message", err)
	}
}
