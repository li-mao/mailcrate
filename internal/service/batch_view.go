package service

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
)

// MailboxView 是面向所属用户的邮箱管理视图。
type MailboxView struct {
	ID       string  `json:"id"`
	Address  string  `json:"address"`
	Nickname string  `json:"nickname"`
	Password *string `json:"password,omitempty"`
}

// QuotaSummary 描述与批次类型关联的限制。零值表示该限制不适用于该类型。
type QuotaSummary struct {
	MailboxHourlyLimit int `json:"mailbox_hourly_limit"`
	BatchLifetimeLimit int `json:"batch_lifetime_limit"`
	BatchDailyLimit    int `json:"batch_daily_limit"`
}

// CapacitySummary 是正式版/自定义版当前容量与可扩容上限。
type CapacitySummary struct {
	MailboxUnits     int `json:"mailbox_units"`
	MaxMailboxUnits  int `json:"max_mailbox_units"`
	SendingUnits     int `json:"sending_units"`
	MaxSendingUnits  int `json:"max_sending_units"`
	RemainingDays    int `json:"remaining_days"`
	MaxRemainingDays int `json:"max_remaining_days"`
}

type DailyQuotaView struct {
	Date               ShanghaiDate `json:"date"`
	MailboxUnits       int          `json:"mailbox_units"`
	SendingUnits       int          `json:"sending_units"`
	MailboxHourlyLimit int          `json:"mailbox_hourly_limit"`
	BatchDailyLimit    int          `json:"batch_daily_limit"`
}

// ThunderbirdConfig 包含全局协议连接设置。
type ThunderbirdConfig struct {
	SMTPHostname   string `json:"smtp_hostname"`
	SMTPPort       int    `json:"smtp_port"`
	SMTPEncryption string `json:"smtp_encryption"`
	IMAPHostname   string `json:"imap_hostname"`
	IMAPPort       int    `json:"imap_port"`
	IMAPEncryption string `json:"imap_encryption"`
}

// BatchView 是有效批次的完整邮箱管理视图。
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

// CurrentMailboxCredential 在轮换邮箱密码时返回。
type CurrentMailboxCredential struct {
	MailboxID string `json:"mailbox_id"`
	Address   string `json:"address"`
	Password  string `json:"password"`
}

func batchView(batch domain.Batch, user domain.User, mailboxes []domain.Mailbox, policy domain.QuotaPolicy, now time.Time, protocol ProtocolConfig) (BatchView, error) {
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
		Mailboxes: mailboxViews, Quota: quotaSummary(batch.Kind, batch.MailboxUnits, batch.SendingUnits, policy),
		Thunderbird: ThunderbirdConfig{
			SMTPHostname: protocol.SMTPHostname, SMTPPort: protocolPort(protocol.SMTPPort, 2525), SMTPEncryption: "starttls",
			IMAPHostname: protocol.IMAPHostname, IMAPPort: protocolPort(protocol.IMAPPort, 1143), IMAPEncryption: "tls",
		},
	}
	if batch.Kind == domain.BatchFormal || batch.Kind == domain.BatchCustom {
		units := batch.MailboxUnits
		if units < 1 {
			units = 1
		}
		sending := batch.SendingUnits
		if sending < 1 {
			sending = 1
		}
		maxSending := policy.MaxSendingMultiplier
		if maxSending < 1 || maxSending > 2 {
			maxSending = 2
		}
		if sending > maxSending {
			sending = maxSending
		}
		view.Capacity = &CapacitySummary{
			MailboxUnits: units, MaxMailboxUnits: maxMailboxUnits,
			SendingUnits: sending, MaxSendingUnits: maxSending,
			RemainingDays: remainingShanghaiDays(now, batch.ExpiresAt), MaxRemainingDays: maxCustomDays,
		}
		view.Daily = dailyQuotasForBatch(batch, policy, now)
	}
	return view, nil
}

func quotaSummary(kind domain.BatchKind, mailboxUnits, sendingUnits int, policy domain.QuotaPolicy) QuotaSummary {
	if kind == domain.BatchFormal || kind == domain.BatchCustom {
		units := mailboxUnits
		if units < 1 {
			units = 1
		}
		sending := sendingUnits
		if sending < 1 {
			sending = 1
		}
		maxSending := policy.MaxSendingMultiplier
		if maxSending < 1 || maxSending > 2 {
			maxSending = 2
		}
		if sending > maxSending {
			sending = maxSending
		}
		return QuotaSummary{
			MailboxHourlyLimit: policy.MailboxHourlyBase * sending,
			BatchDailyLimit:    policy.MailboxDailyUnitBase * units * sending,
		}
	}
	return QuotaSummary{MailboxHourlyLimit: 5, BatchLifetimeLimit: 20}
}

func dailyQuotasForBatch(batch domain.Batch, policy domain.QuotaPolicy, now time.Time) []DailyQuotaView {
	units := batch.MailboxUnits
	if units < 1 {
		units = 1
	}
	sending := batch.SendingUnits
	if sending < 1 {
		sending = 1
	}
	maxSending := policy.MaxSendingMultiplier
	if maxSending < 1 || maxSending > 2 {
		maxSending = 2
	}
	if sending > maxSending {
		sending = maxSending
	}
	var firstDate time.Time
	if batch.Kind == domain.BatchFormal {
		firstDate = shanghai.DayStart(batch.CreatedAt)
	} else {
		firstDate = shanghai.DayStart(now)
	}
	expiryDate := shanghai.DayStart(batch.ExpiresAt)
	if !expiryDate.After(firstDate) {
		return nil
	}
	dayCount := int(expiryDate.Sub(firstDate).Hours() / 24)
	rows := make([]DailyQuotaView, 0, dayCount)
	for index := 0; index < dayCount; index++ {
		date := ShanghaiDate(shanghai.Date(firstDate.AddDate(0, 0, index)))
		rows = append(rows, DailyQuotaView{
			Date: date, MailboxUnits: units, SendingUnits: sending,
			MailboxHourlyLimit: policy.MailboxHourlyBase * sending,
			BatchDailyLimit:    policy.MailboxDailyUnitBase * units * sending,
		})
	}
	return rows
}

func protocolPort(configured, fallback int) int {
	if configured > 0 {
		return configured
	}
	return fallback
}
