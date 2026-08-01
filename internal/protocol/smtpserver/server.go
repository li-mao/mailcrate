// Package smtpserver adapts the mail policy service to go-smtp's protocol
// server. It intentionally contains no persistence or batch policy logic.
package smtpserver

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/emersion/go-sasl"
	gosmtp "github.com/emersion/go-smtp"
	"github.com/limao/mailsendbox/internal/mail"
)

type Backend struct{ service *mail.Service }

type Server = gosmtp.Server

func NewBackend(service *mail.Service) *Backend { return &Backend{service: service} }

func NewServer(service *mail.Service) *Server { return gosmtp.NewServer(NewBackend(service)) }

func (b *Backend) NewSession(_ *gosmtp.Conn) (gosmtp.Session, error) {
	return newSession(b.service), nil
}

type session struct {
	service       *mail.Service
	account       mail.Account
	authenticated bool
	from          string
	recipients    []string
}

func newSession(service *mail.Service) *session { return &session{service: service} }

func (s *session) AuthMechanisms() []string { return []string{sasl.Plain} }

func (s *session) Auth(mechanism string) (sasl.Server, error) {
	if mechanism != sasl.Plain {
		return nil, gosmtp.ErrAuthUnsupported
	}
	return sasl.NewPlainServer(func(_, username, password string) error {
		if s.service == nil {
			return gosmtp.ErrAuthFailed
		}
		account, err := s.service.Authenticate(context.Background(), username, password)
		if err != nil {
			return gosmtp.ErrAuthFailed
		}
		s.account, s.authenticated = account, true
		return nil
	}), nil
}

func (s *session) Mail(from string, _ *gosmtp.MailOptions) error {
	if !s.authenticated {
		return gosmtp.ErrAuthRequired
	}
	s.from = from
	s.recipients = nil
	return nil
}

func (s *session) Rcpt(to string, _ *gosmtp.RcptOptions) error {
	if !s.authenticated {
		return gosmtp.ErrAuthRequired
	}
	if len(s.recipients) >= 4 {
		return errors.New("too many recipients")
	}
	s.recipients = append(s.recipients, strings.TrimSpace(to))
	return nil
}

func (s *session) Data(reader io.Reader) error {
	if !s.authenticated {
		return gosmtp.ErrAuthRequired
	}
	raw, err := io.ReadAll(io.LimitReader(reader, 16*1024+1))
	if err != nil {
		return err
	}
	if len(raw) > 16*1024 {
		return errors.New("message exceeds 16 KiB")
	}
	return s.service.Deliver(context.Background(), s.account, s.from, s.recipients, raw)
}

func (s *session) Reset()        { s.from, s.recipients = "", nil }
func (s *session) Logout() error { s.Reset(); return nil }
