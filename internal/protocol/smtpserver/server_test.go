package smtpserver

import (
	"testing"

	smtp "github.com/emersion/go-smtp"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/mail"
)

func TestSessionRequiresAuthenticationBeforeMail(t *testing.T) {
	session := newSession(mail.NewService(nil, nil, nil, domain.QuotaPolicy{}))
	if err := session.Mail("sender@mail.test", nil); err != smtp.ErrAuthRequired {
		t.Fatalf("Mail error = %v, want authentication required", err)
	}
}
