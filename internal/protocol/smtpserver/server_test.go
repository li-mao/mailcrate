package smtpserver

import (
	"testing"

	smtp "github.com/emersion/go-smtp"
	"github.com/limao/mailsendbox/internal/mail"
)

func TestSessionRequiresAuthenticationBeforeMail(t *testing.T) {
	session := newSession(mail.NewService(nil, nil, nil))
	if err := session.Mail("sender@mail.test", nil); err != smtp.ErrAuthRequired {
		t.Fatalf("Mail error = %v, want authentication required", err)
	}
}
