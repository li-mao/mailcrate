package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

var (
	ErrCapacityRequestInvalid = errors.New("capacity request is invalid")
	ErrCapacityForbidden      = errors.New("capacity redemption is forbidden")
	ErrCapacityRejected       = errors.New("capacity redemption was rejected")
	errCapacityPreflightDone  = errors.New("capacity preflight complete")
)

const (
	maxMailboxUnits = 99
	maxMailboxes    = 500
)

type CapacityRequest struct {
	Purpose    domain.UnitPurpose
	Codes      []string
	StartDate  *ShanghaiDate
	DayCount   int
	LayerCount int
}

type CapacityStore interface {
	WithTx(context.Context, func(store.Tx) error) error
}

type MailboxPreparer interface {
	Prepare(context.Context, string, time.Time) (domain.Mailbox, error)
}

type defaultMailboxPreparer struct{}

type CapacityService struct {
	store      CapacityStore
	clock      clock.Clock
	mailDomain string
	pepper     []byte
	protocol   ProtocolConfig
	preparer   MailboxPreparer
	audit      *AuditService
}

// WithAudit enables best-effort security event recording.
func (s *CapacityService) WithAudit(audit *AuditService) *CapacityService {
	s.audit = audit
	return s
}

func NewCapacityService(capacityStore CapacityStore, timeSource clock.Clock, mailDomain, pepper string, protocol ProtocolConfig, preparers ...MailboxPreparer) (*CapacityService, error) {
	if capacityStore == nil || timeSource == nil || strings.TrimSpace(pepper) == "" {
		return nil, fmt.Errorf("capacity service dependencies are required")
	}
	mailDomain = strings.ToLower(strings.TrimSpace(mailDomain))
	if mailDomain == "" {
		mailDomain = "mail.test"
	}
	if !validProtocolHostname(mailDomain) || !validProtocolConfig(protocol) {
		return nil, fmt.Errorf("capacity service protocol configuration is invalid")
	}
	preparer := MailboxPreparer(defaultMailboxPreparer{})
	if len(preparers) > 1 || (len(preparers) == 1 && preparers[0] == nil) {
		return nil, fmt.Errorf("capacity service mailbox preparer is invalid")
	}
	if len(preparers) == 1 {
		preparer = preparers[0]
	}
	return &CapacityService{
		store: capacityStore, clock: timeSource, mailDomain: mailDomain,
		pepper: append([]byte(nil), pepper...), protocol: protocol, preparer: preparer,
	}, nil
}

func (s *CapacityService) Redeem(ctx context.Context, userID string, request CapacityRequest) (BatchView, error) {
	canonicalCodes, hashes, err := s.validateRequest(request)
	if err != nil {
		return BatchView{}, err
	}
	now := s.clock.Now().UTC()
	if err := s.preflight(ctx, userID, request, hashes, now); err != nil {
		return BatchView{}, err
	}
	prepared, err := s.prepareMailboxes(ctx, request.Purpose, len(canonicalCodes), now)
	if err != nil {
		return BatchView{}, fmt.Errorf("prepare capacity mailboxes: %w", err)
	}

	var view BatchView
	err = s.store.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.Role != domain.RoleUser {
			return ErrCapacityForbidden
		}
		batch, err := tx.GetActiveBatch(ctx, userID, now)
		if err != nil {
			return err
		}
		if batch == nil || batch.Kind != domain.BatchFormal {
			return ErrCapacityRejected
		}
		mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		mailboxUnits, layers, err := capacityState(ctx, tx, *batch)
		if err != nil {
			return err
		}
		dates, err := validateCapacityLimits(request, now, *batch, len(mailboxes), mailboxUnits, layers)
		if err != nil {
			return err
		}
		consumed, err := tx.ConsumeUnitCodes(ctx, hashes, userID, now)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			return ErrCapacityRejected
		}
		if err != nil {
			return err
		}
		switch request.Purpose {
		case domain.UnitPurposeMailbox:
			for index, code := range consumed {
				if err := tx.InsertMailboxUnitRedemption(ctx, domain.UnitRedemption{
					CodeID: code.ID, UserID: userID, BatchID: batch.ID,
					Purpose: domain.UnitPurposeMailbox, RedeemedAt: now,
				}); err != nil {
					return err
				}
				for mailboxIndex := 0; mailboxIndex < formalMailboxCount; mailboxIndex++ {
					mailbox := prepared[index*formalMailboxCount+mailboxIndex]
					mailbox.BatchID = batch.ID
					if err := tx.InsertMailbox(ctx, mailbox); err != nil {
						return err
					}
				}
			}
		case domain.UnitPurposeSending:
			codeIndex := 0
			for _, date := range dates {
				dateValue := string(date)
				for range request.LayerCount {
					code := consumed[codeIndex]
					codeIndex++
					if err := tx.InsertSendingRedemption(ctx, domain.UnitRedemption{
						CodeID: code.ID, UserID: userID, BatchID: batch.ID,
						Purpose: domain.UnitPurposeSending, TargetDate: &dateValue, RedeemedAt: now,
					}); err != nil {
						return err
					}
				}
			}
		}
		mailboxes, err = tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		mailboxUnits, layers, err = capacityState(ctx, tx, *batch)
		if err != nil {
			return err
		}
		view, err = batchView(*batch, user, mailboxes, mailboxUnits, layers, now, s.protocol)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrCapacityRequestInvalid) || errors.Is(err, ErrCapacityForbidden) || errors.Is(err, ErrCapacityRejected) {
			return BatchView{}, err
		}
		return BatchView{}, fmt.Errorf("redeem capacity: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "unit_redeemed", "user", userID,
			map[string]string{"purpose": string(request.Purpose), "units": strconv.Itoa(len(canonicalCodes))})
	}
	return view, nil
}

func (s *CapacityService) preflight(ctx context.Context, userID string, request CapacityRequest, hashes [][]byte, now time.Time) error {
	err := s.store.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.Role != domain.RoleUser {
			return ErrCapacityForbidden
		}
		batch, err := tx.GetActiveBatch(ctx, userID, now)
		if err != nil {
			return err
		}
		if batch == nil || batch.Kind != domain.BatchFormal {
			return ErrCapacityRejected
		}
		mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		mailboxUnits, layers, err := capacityState(ctx, tx, *batch)
		if err != nil {
			return err
		}
		if _, err := validateCapacityLimits(request, now, *batch, len(mailboxes), mailboxUnits, layers); err != nil {
			return err
		}
		if _, err := tx.ConsumeUnitCodes(ctx, hashes, userID, now); errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			return ErrCapacityRejected
		} else if err != nil {
			return err
		}
		return errCapacityPreflightDone
	})
	if errors.Is(err, errCapacityPreflightDone) {
		return nil
	}
	if errors.Is(err, ErrCapacityRequestInvalid) || errors.Is(err, ErrCapacityForbidden) || errors.Is(err, ErrCapacityRejected) {
		return err
	}
	return fmt.Errorf("preflight capacity: %w", err)
}

func (s *CapacityService) validateRequest(request CapacityRequest) ([]string, [][]byte, error) {
	if len(request.Codes) == 0 || len(request.Codes) > 100 {
		return nil, nil, ErrCapacityRequestInvalid
	}
	switch request.Purpose {
	case domain.UnitPurposeMailbox:
		if request.StartDate != nil || request.DayCount != 0 || request.LayerCount != 0 || len(request.Codes) > maxMailboxUnits {
			return nil, nil, ErrCapacityRequestInvalid
		}
	case domain.UnitPurposeSending:
		if request.StartDate == nil || request.DayCount < 1 || request.DayCount > 7 || request.LayerCount < 1 || request.LayerCount > 3 || len(request.Codes) != request.DayCount*request.LayerCount {
			return nil, nil, ErrCapacityRequestInvalid
		}
		if _, err := parseShanghaiDate(string(*request.StartDate)); err != nil {
			return nil, nil, ErrCapacityRequestInvalid
		}
	default:
		return nil, nil, ErrCapacityRequestInvalid
	}
	canonicalCodes := make([]string, len(request.Codes))
	hashes := make([][]byte, len(request.Codes))
	seen := make(map[string]struct{}, len(request.Codes))
	for index, plain := range request.Codes {
		canonical, ok := canonicalActivationCode(plain)
		if !ok {
			return nil, nil, ErrCapacityRequestInvalid
		}
		if _, duplicate := seen[canonical]; duplicate {
			return nil, nil, ErrCapacityRequestInvalid
		}
		seen[canonical] = struct{}{}
		canonicalCodes[index] = canonical
		hashes[index] = s.digest(canonical)
	}
	return canonicalCodes, hashes, nil
}

func validateCapacityLimits(request CapacityRequest, now time.Time, batch domain.Batch, mailboxCount, mailboxUnits int, layers map[string]int) ([]ShanghaiDate, error) {
	if request.Purpose == domain.UnitPurposeMailbox {
		if mailboxUnits+len(request.Codes) > maxMailboxUnits || mailboxCount+formalMailboxCount*len(request.Codes) > maxMailboxes {
			return nil, ErrCapacityRejected
		}
		return nil, nil
	}
	start, _ := parseShanghaiDate(string(*request.StartDate))
	today, _ := parseShanghaiDate(string(shanghaiDate(now)))
	batchStart, _ := parseShanghaiDate(string(shanghaiDate(batch.CreatedAt)))
	batchEnd := batchStart.AddDate(0, 0, 7)
	if start.Before(today) || start.Before(batchStart) || !start.AddDate(0, 0, request.DayCount).Before(batchEnd.AddDate(0, 0, 1)) {
		return nil, ErrCapacityRequestInvalid
	}
	dates := make([]ShanghaiDate, request.DayCount)
	for index := range dates {
		date := shanghaiDate(start.AddDate(0, 0, index))
		if layers[string(date)]+request.LayerCount > 3 {
			return nil, ErrCapacityRejected
		}
		dates[index] = date
	}
	return dates, nil
}

func (s *CapacityService) prepareMailboxes(parent context.Context, purpose domain.UnitPurpose, units int, now time.Time) ([]domain.Mailbox, error) {
	if purpose != domain.UnitPurposeMailbox {
		return nil, nil
	}
	mailboxes := make([]domain.Mailbox, units*formalMailboxCount)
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
	localPart, err := randomUUID()
	if err != nil {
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
	return domain.Mailbox{ID: mailboxID, LocalPart: localPart, Address: localPart + "@" + mailDomain,
		PasswordHash: passwordHash, PasswordPlaintext: &password, CreatedAt: now}, nil
}

func (s *CapacityService) digest(canonical string) []byte {
	hash := sha256.New()
	hash.Write(s.pepper)
	hash.Write([]byte{0})
	hash.Write([]byte(canonical))
	return hash.Sum(nil)
}
