package smtpserver

import (
	"fmt"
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

func TestSessionAcceptsMoreThanFourRecipients(t *testing.T) {
	session := newSession(mail.NewService(nil, nil, nil, domain.QuotaPolicy{}))
	session.authenticated = true
	for index := 1; index <= 5; index++ {
		if err := session.Rcpt(fmt.Sprintf("r%d@mail.test", index), nil); err != nil {
			t.Fatalf("Rcpt %d = %v, want accepted", index, err)
		}
	}
	if len(session.recipients) != 5 {
		t.Fatalf("recipients = %d, want 5", len(session.recipients))
	}
}
