package service

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

func (s *CapacityService) prepareMailboxes(parent context.Context, count int, expiresAt, now time.Time) ([]domain.Mailbox, error) {
	if count == 0 {
		return nil, nil
	}
	mailboxes := make([]domain.Mailbox, count)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	jobs := make(chan int)
	errCh := make(chan error, 1)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if err := ctx.Err(); err != nil {
					return
				}
				mailbox, err := s.preparer.Prepare(ctx, s.mailDomain, now)
				if err != nil {
					select {
					case errCh <- err:
					default:
					}
					cancel()
					return
				}
				mailbox.ExpiresAt = expiresAt
				mailboxes[index] = mailbox
			}
		}()
	}
dispatch:
	for index := range mailboxes {
		select {
		case jobs <- index:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	workers.Wait()
	select {
	case err := <-errCh:
		return nil, err
	default:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return mailboxes, nil
}

func (defaultMailboxPreparer) Prepare(ctx context.Context, mailDomain string, now time.Time) (domain.Mailbox, error) {
	if err := ctx.Err(); err != nil {
		return domain.Mailbox{}, err
	}
	mailboxID, err := randomUUID()
	if err != nil {
		return domain.Mailbox{}, err
	}
	password, err := domain.Generate(mailboxPasswordBytes)
	if err != nil {
		return domain.Mailbox{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Mailbox{}, err
	}
	passwordHash, err := domain.Hash(password)
	if err != nil {
		return domain.Mailbox{}, err
	}
	return domain.Mailbox{ID: mailboxID, LocalPart: mailboxID, Address: mailboxID + "@" + mailDomain,
		PasswordHash: passwordHash, PasswordPlaintext: &password, CreatedAt: now}, nil
}

func (s *CapacityService) digest(canonical string) []byte {
	hash := sha256.New()
	hash.Write(s.pepper)
	hash.Write([]byte{0})
	hash.Write([]byte(canonical))
	return hash.Sum(nil)
}
