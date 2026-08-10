package service

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
)

type MailboxView struct {
	ID       string  `json:"id"`
	Address  string  `json:"address"`
	Nickname string  `json:"nickname"`
	Password *string `json:"password,omitempty"`
}

// QuotaSummary describes the limits associated with a batch kind. A zero
// value means that limit does not apply to that kind.
type QuotaSummary struct {
	MailboxHourlyLimit int `json:"mailbox_hourly_limit"`
	BatchLifetimeLimit int `json:"batch_lifetime_limit"`
	BatchDailyLimit    int `json:"batch_daily_limit"`
}

type CapacitySummary struct {
	MailboxUnits    int `json:"mailbox_units"`
	MaxMailboxUnits int `json:"max_mailbox_units"`
}

type DailyQuotaView struct {
	Date               ShanghaiDate `json:"date"`
	MailboxUnits       int          `json:"mailbox_units"`
	SendingUnits       int          `json:"sending_units"`
	MailboxHourlyLimit int          `json:"mailbox_hourly_limit"`
	BatchDailyLimit    int          `json:"batch_daily_limit"`
}

// ThunderbirdConfig contains the application-wide protocol connection settings.
type ThunderbirdConfig struct {
	SMTPHostname   string `json:"smtp_hostname"`
	SMTPPort       int    `json:"smtp_port"`
	SMTPEncryption string `json:"smtp_encryption"`
	IMAPHostname   string `json:"imap_hostname"`
	IMAPPort       int    `json:"imap_port"`
	IMAPEncryption string `json:"imap_encryption"`
}

// BatchView is the complete mailbox-management representation of a live batch.
type BatchView struct {
	ID          string            `json:"id"`
	Kind        domain.BatchKind  `json:"kind"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	Mailboxes   []MailboxView     `json:"mailboxes"`
	Quota       QuotaSummary      `json:"quota"`
	Capacity    *CapacitySummary  `json:"capacity,omitempty"`
	Daily       []DailyQuotaView  `json:"daily,omitempty"`
	Thunderbird ThunderbirdConfig `json:"thunderbird"`
}

// CurrentMailboxCredential is returned when rotating a mailbox password.
type CurrentMailboxCredential struct {
	MailboxID string `json:"mailbox_id"`
	Address   string `json:"address"`
	Password  string `json:"password"`
}

func batchView(batch domain.Batch, user domain.User, mailboxes []domain.Mailbox, redemptions []domain.UnitRedemption, policy domain.QuotaPolicy, now time.Time, protocol ProtocolConfig) (BatchView, error) {
	if batch.UserID != user.ID {
		return BatchView{}, fmt.Errorf("batch ownership metadata is inconsistent")
	}
	mailboxViews := make([]MailboxView, 0, len(mailboxes))
	for _, mailbox := range mailboxes {
		if mailbox.BatchID != batch.ID {
			return BatchView{}, fmt.Errorf("mailbox ownership metadata is inconsistent")
		}
		if !mailbox.ExpiresAt.IsZero() && !mailbox.ExpiresAt.After(now) {
			continue
		}
		view := MailboxView{ID: mailbox.ID, Address: mailbox.Address, Nickname: mailbox.Nickname}
		if mailbox.PasswordPlaintext != nil {
			if strings.TrimSpace(*mailbox.PasswordPlaintext) == "" {
				return BatchView{}, fmt.Errorf("mailbox password plaintext is invalid")
			}
			password := *mailbox.PasswordPlaintext
			view.Password = &password
		}
		mailboxViews = append(mailboxViews, view)
	}
	sort.Slice(mailboxViews, func(i, j int) bool { return mailboxViews[i].Address < mailboxViews[j].Address })
	view := BatchView{
		ID: batch.ID, Kind: batch.Kind, CreatedAt: batch.CreatedAt.UTC(), ExpiresAt: batch.ExpiresAt.UTC(),
		Mailboxes: mailboxViews, Quota: quotaFor(batch.Kind),
		Thunderbird: ThunderbirdConfig{
			SMTPHostname: protocol.SMTPHostname, SMTPPort: protocolPort(protocol.SMTPPort, 2525), SMTPEncryption: "starttls",
			IMAPHostname: protocol.IMAPHostname, IMAPPort: protocolPort(protocol.IMAPPort, 1143), IMAPEncryption: "tls",
		},
	}
	if batch.Kind == domain.BatchFormal {
		view.Capacity = &CapacitySummary{
			MailboxUnits:    currentMailboxUnits(redemptions, now),
			MaxMailboxUnits: maxMailboxUnits,
		}
		view.Daily = dailyQuotas(batch, redemptions, policy)
	}
	return view, nil
}

// currentMailboxUnits returns the mailbox units active today: the base unit
// plus every redeemed mailbox group whose window covers today.
func currentMailboxUnits(redemptions []domain.UnitRedemption, now time.Time) int {
	today := shanghaiDate(now)
	units := 1
	seen := make(map[string]bool)
	for _, redemption := range redemptions {
		if redemption.Purpose != domain.UnitPurposeMailbox || redemption.StartDate == nil || redemption.EndDate == nil {
			continue
		}
		if seen[redemption.RedemptionGroup] {
			continue
		}
		seen[redemption.RedemptionGroup] = true
		if shanghai.Covers(string(today), *redemption.StartDate, *redemption.EndDate) {
			units += redemption.Units
		}
	}
	return units
}

// dailyQuotas derives one row per Shanghai calendar day from batch creation to
// batch expiry, using the active mailbox and sending units of each day.
func dailyQuotas(batch domain.Batch, redemptions []domain.UnitRedemption, policy domain.QuotaPolicy) []DailyQuotaView {
	firstDate := shanghaiDate(batch.CreatedAt)
	firstMidnight, _ := parseShanghaiDate(string(firstDate))
	expiryDate, _ := parseShanghaiDate(string(shanghaiDate(batch.ExpiresAt)))
	if expiryDate.Before(firstMidnight) || expiryDate.Equal(firstMidnight) {
		return nil
	}
	dayCount := int(expiryDate.Sub(firstMidnight).Hours() / 24)
	dates := make([]ShanghaiDate, dayCount)
	for index := range dates {
		dates[index] = shanghaiDate(firstMidnight.AddDate(0, 0, index))
	}
	mailboxUnits, sendingUnits := perDayUnits(redemptions, dates)
	daily := make([]DailyQuotaView, dayCount)
	for index, date := range dates {
		units := mailboxUnits[date]
		sending := sendingUnits[date]
		multiplier := 1 + sending
		if multiplier > policy.MaxSendingMultiplier {
			multiplier = policy.MaxSendingMultiplier
		}
		daily[index] = DailyQuotaView{
			Date: date, MailboxUnits: units, SendingUnits: sending,
			MailboxHourlyLimit: policy.MailboxHourlyBase * multiplier,
			BatchDailyLimit:    policy.MailboxDailyUnitBase * units * multiplier,
		}
	}
	return daily
}

func quotaFor(kind domain.BatchKind) QuotaSummary {
	if kind == domain.BatchFormal {
		return QuotaSummary{MailboxHourlyLimit: 15, BatchDailyLimit: 100}
	}
	return QuotaSummary{MailboxHourlyLimit: 5, BatchLifetimeLimit: 20}
}

func protocolPort(configured, fallback int) int {
	if configured > 0 {
		return configured
	}
	return fallback
}
