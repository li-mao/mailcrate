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
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
)

var (
	ErrCapacityRequestInvalid = errors.New("capacity request is invalid")
	ErrCapacityForbidden      = errors.New("capacity redemption is forbidden")
	ErrCapacityRejected       = errors.New("capacity redemption was rejected")
)

const (
	maxMailboxUnits = 99
	maxMailboxes    = 500
	maxCustomDays   = 30
	maxRentalDays   = 30
	customMaxCodes  = 99 * 2 * 30
)

// CapacityRequest 是正式版转自定义版或自定义版扩容的目标值。
// Days 是目标剩余上海自然日数，MailboxUnits/SendingUnits 是目标总量。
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

// WithAudit 启用尽力而为的安全事件记录。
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
		policy.MaxSendingMultiplier = 2
	}
	if policy.MaxSendingMultiplier > 2 {
		policy.MaxSendingMultiplier = 2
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

// Redeem 把正式版转换为自定义版，或扩容已有自定义版。
func (s *CapacityService) Redeem(ctx context.Context, userID string, request CapacityRequest) (BatchView, error) {
	hashes, err := s.validateRequest(request)
	if err != nil {
		return BatchView{}, err
	}
	now := s.clock.Now().UTC()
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
		if batch == nil {
			return ErrCapacityRejected
		}
		switch batch.Kind {
		case domain.BatchFormal:
			view, err = s.createCustom(ctx, tx, user, *batch, request, hashes, now)
			return err
		case domain.BatchCustom:
			view, err = s.extendCustom(ctx, tx, user, *batch, request, hashes, now)
			return err
		default:
			// 试用版不能直接兑换自定义版。
			return ErrCapacityRejected
		}
	})
	if err != nil {
		if errors.Is(err, ErrCapacityRequestInvalid) || errors.Is(err, ErrCapacityForbidden) || errors.Is(err, ErrCapacityRejected) {
			return BatchView{}, err
		}
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			return BatchView{}, ErrCapacityRejected
		}
		return BatchView{}, fmt.Errorf("redeem custom capacity: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "custom_capacity_redeemed", "user", userID,
			map[string]string{
				"days":          strconv.Itoa(request.Days),
				"mailbox_units": strconv.Itoa(request.MailboxUnits),
				"sending_units": strconv.Itoa(request.SendingUnits),
				"codes":         strconv.Itoa(len(request.Codes)),
			})
	}
	return view, nil
}

func (s *CapacityService) createCustom(ctx context.Context, tx store.Tx, user domain.User, current domain.Batch, request CapacityRequest, hashes [][]byte, now time.Time) (BatchView, error) {
	if current.Kind != domain.BatchFormal {
		return BatchView{}, ErrCapacityRejected
	}
	if request.MailboxUnits*formalMailboxCount > maxMailboxes {
		return BatchView{}, ErrCapacityRejected
	}
	expectedCodes := request.MailboxUnits * request.SendingUnits * request.Days
	if expectedCodes <= 0 || len(hashes) != expectedCodes {
		return BatchView{}, ErrCapacityRejected
	}
	expiresAt, err := windowEnd(now, request.Days)
	if err != nil {
		return BatchView{}, ErrCapacityRequestInvalid
	}
	prepared, err := s.prepareMailboxes(ctx, request.MailboxUnits*formalMailboxCount, expiresAt, now)
	if err != nil {
		return BatchView{}, fmt.Errorf("prepare custom mailboxes: %w", err)
	}
	batchID, err := randomUUID()
	if err != nil {
		return BatchView{}, err
	}
	batch := domain.Batch{
		ID: batchID, UserID: user.ID, Kind: domain.BatchCustom,
		CreatedAt: now, ExpiresAt: expiresAt,
		MailboxUnits: request.MailboxUnits, SendingUnits: request.SendingUnits,
	}
	// 正式版和它的邮箱/邮件全部作废，不抵扣剩余时间。
	if err := tx.DeleteBatchData(ctx, current.ID); err != nil {
		return BatchView{}, fmt.Errorf("delete formal batch: %w", err)
	}
	if err := tx.InsertBatch(ctx, batch); err != nil {
		return BatchView{}, err
	}
	if _, err := tx.ConsumeUnitCodes(ctx, hashes, user.ID, batch.ID, now); err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			return BatchView{}, ErrCapacityRejected
		}
		return BatchView{}, err
	}
	for _, mailbox := range prepared {
		mailbox.BatchID = batch.ID
		if err := tx.InsertMailbox(ctx, mailbox); err != nil {
			return BatchView{}, err
		}
	}
	mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
	if err != nil {
		return BatchView{}, err
	}
	return batchView(batch, user, mailboxes, s.policy, now, s.protocol)
}

func (s *CapacityService) extendCustom(ctx context.Context, tx store.Tx, user domain.User, current domain.Batch, request CapacityRequest, hashes [][]byte, now time.Time) (BatchView, error) {
	if request.MailboxUnits < current.MailboxUnits || request.SendingUnits < current.SendingUnits {
		return BatchView{}, ErrCapacityRejected
	}
	currentDays := remainingShanghaiDays(now, current.ExpiresAt)
	if request.Days < currentDays || request.Days > maxCustomDays {
		return BatchView{}, ErrCapacityRejected
	}
	if request.MailboxUnits*formalMailboxCount > maxMailboxes {
		return BatchView{}, ErrCapacityRejected
	}
	expectedCodes := request.MailboxUnits*request.SendingUnits*request.Days -
		current.MailboxUnits*current.SendingUnits*currentDays
	if expectedCodes <= 0 || len(hashes) != expectedCodes {
		return BatchView{}, ErrCapacityRejected
	}
	expiresAt, err := windowEnd(now, request.Days)
	if err != nil {
		return BatchView{}, ErrCapacityRequestInvalid
	}
	prepared, err := s.prepareMailboxes(ctx, (request.MailboxUnits-current.MailboxUnits)*formalMailboxCount, expiresAt, now)
	if err != nil {
		return BatchView{}, fmt.Errorf("prepare custom mailboxes: %w", err)
	}
	if _, err := tx.ConsumeUnitCodes(ctx, hashes, user.ID, current.ID, now); err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			return BatchView{}, ErrCapacityRejected
		}
		return BatchView{}, err
	}
	for _, mailbox := range prepared {
		mailbox.BatchID = current.ID
		if err := tx.InsertMailbox(ctx, mailbox); err != nil {
			return BatchView{}, err
		}
	}
	if err := tx.UpdateMailboxesExpiry(ctx, current.ID, expiresAt); err != nil {
		return BatchView{}, err
	}
	if err := tx.UpdateBatchCapacity(ctx, current.ID, request.MailboxUnits, request.SendingUnits, expiresAt); err != nil {
		return BatchView{}, err
	}
	current.MailboxUnits = request.MailboxUnits
	current.SendingUnits = request.SendingUnits
	current.ExpiresAt = expiresAt
	mailboxes, err := tx.ListMailboxes(ctx, current.ID)
	if err != nil {
		return BatchView{}, err
	}
	return batchView(current, user, mailboxes, s.policy, now, s.protocol)
}

func (s *CapacityService) validateRequest(request CapacityRequest) ([][]byte, error) {
	if request.Days < 1 || request.Days > maxCustomDays ||
		request.MailboxUnits < 1 || request.MailboxUnits > maxMailboxUnits ||
		request.SendingUnits < 1 || request.SendingUnits > s.policy.MaxSendingMultiplier ||
		len(request.Codes) == 0 || len(request.Codes) > customMaxCodes {
		return nil, ErrCapacityRequestInvalid
	}
	hashes := make([][]byte, len(request.Codes))
	seen := make(map[string]struct{}, len(request.Codes))
	for index, plain := range request.Codes {
		canonical, ok := canonicalActivationCode(plain)
		if !ok {
			return nil, ErrCapacityRequestInvalid
		}
		if _, duplicate := seen[canonical]; duplicate {
			return nil, ErrCapacityRequestInvalid
		}
		seen[canonical] = struct{}{}
		hashes[index] = s.digest(canonical)
	}
	return hashes, nil
}

// remainingShanghaiDays 返回从 now 所在上海自然日到到期日之间的天数。
func remainingShanghaiDays(now, expires time.Time) int {
	start := shanghai.DayStart(now)
	end := expires.In(shanghai.Location)
	days := int(end.Sub(start) / (24 * time.Hour))
	if days < 0 {
		return 0
	}
	return days
}
