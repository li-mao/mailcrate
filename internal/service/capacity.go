package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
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
	maxRentalDays   = 30
)

type CapacityRequest struct {
	Days         int
	MailboxUnits int
	SendingUnits int
	Codes        []string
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
	policy     domain.QuotaPolicy
	preparer   MailboxPreparer
	audit      *AuditService
}

// WithAudit enables best-effort security event recording.
func (s *CapacityService) WithAudit(audit *AuditService) *CapacityService {
	s.audit = audit
	return s
}

func NewCapacityService(capacityStore CapacityStore, timeSource clock.Clock, mailDomain, pepper string, policy domain.QuotaPolicy, protocol ProtocolConfig, preparers ...MailboxPreparer) (*CapacityService, error) {
	if capacityStore == nil || timeSource == nil || strings.TrimSpace(pepper) == "" {
		return nil, fmt.Errorf("capacity service dependencies are required")
	}
	if policy.MailboxHourlyBase <= 0 {
		policy.MailboxHourlyBase = 15
	}
	if policy.MailboxDailyUnitBase <= 0 {
		policy.MailboxDailyUnitBase = 100
	}
	if policy.MaxSendingMultiplier <= 0 {
		policy.MaxSendingMultiplier = 3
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
		pepper: append([]byte(nil), pepper...), protocol: protocol, policy: policy, preparer: preparer,
	}, nil
}

func (s *CapacityService) Redeem(ctx context.Context, userID string, request CapacityRequest) (BatchView, error) {
	_, hashes, err := s.validateRequest(request)
	if err != nil {
		return BatchView{}, err
	}
	now := s.clock.Now().UTC()
	end, err := windowEnd(now, request.Days)
	if err != nil {
		return BatchView{}, ErrCapacityRequestInvalid
	}
	if err := s.preflight(ctx, userID, request, hashes, now); err != nil {
		return BatchView{}, err
	}
	prepared, err := s.prepareMailboxes(ctx, request.MailboxUnits*formalMailboxCount, end, now)
	if err != nil {
		return BatchView{}, fmt.Errorf("prepare capacity mailboxes: %w", err)
	}
	startDate := string(shanghaiDate(now))
	endDate := string(shanghaiDate(end))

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
		existing, err := tx.ListRedemptions(ctx, batch.ID)
		if err != nil {
			return err
		}
		mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		newExpiry, err := s.validateWindowCapacity(existing, request, *batch, len(mailboxes), now)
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
		codeIndex := 0
		if request.MailboxUnits > 0 {
			group, err := randomUUID()
			if err != nil {
				return err
			}
			for range request.MailboxUnits * request.Days {
				code := consumed[codeIndex]
				codeIndex++
				if err := tx.InsertUnitRedemption(ctx, domain.UnitRedemption{
					CodeID: code.ID, UserID: userID, BatchID: batch.ID,
					Purpose: domain.UnitPurposeMailbox, RedemptionGroup: group,
					StartDate: &startDate, EndDate: &endDate, Units: request.MailboxUnits, RedeemedAt: now,
				}); err != nil {
					return err
				}
			}
			for _, mailbox := range prepared {
				mailbox.BatchID = batch.ID
				if err := tx.InsertMailbox(ctx, mailbox); err != nil {
					return err
				}
			}
		}
		if request.SendingUnits > 0 {
			group, err := randomUUID()
			if err != nil {
				return err
			}
			for range request.SendingUnits * request.Days {
				code := consumed[codeIndex]
				codeIndex++
				if err := tx.InsertUnitRedemption(ctx, domain.UnitRedemption{
					CodeID: code.ID, UserID: userID, BatchID: batch.ID,
					Purpose: domain.UnitPurposeSending, RedemptionGroup: group,
					StartDate: &startDate, EndDate: &endDate, Units: request.SendingUnits, RedeemedAt: now,
				}); err != nil {
					return err
				}
			}
		}
		if err := tx.UpdateBatchExpiry(ctx, batch.ID, newExpiry); err != nil {
			return err
		}
		batch.ExpiresAt = newExpiry
		mailboxes, err = tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		redemptions, err := tx.ListRedemptions(ctx, batch.ID)
		if err != nil {
			return err
		}
		view, err = batchView(*batch, user, mailboxes, redemptions, s.policy, now, s.protocol)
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
			map[string]string{
				"days":          strconv.Itoa(request.Days),
				"mailbox_units": strconv.Itoa(request.MailboxUnits),
				"sending_units": strconv.Itoa(request.SendingUnits),
			})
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
		existing, err := tx.ListRedemptions(ctx, batch.ID)
		if err != nil {
			return err
		}
		mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		if _, err := s.validateWindowCapacity(existing, request, *batch, len(mailboxes), now); err != nil {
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
	maxSendingUnits := s.policy.MaxSendingMultiplier - 1
	if request.Days < 1 || request.Days > maxRentalDays ||
		request.MailboxUnits < 0 || request.SendingUnits < 0 ||
		request.MailboxUnits+request.SendingUnits == 0 ||
		request.SendingUnits > maxSendingUnits ||
		len(request.Codes) != (request.MailboxUnits+request.SendingUnits)*request.Days {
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
