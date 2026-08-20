package service

import (
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
)

func windowDates(now time.Time, days int) ([]ShanghaiDate, error) {
	today, err := parseShanghaiDate(string(shanghaiDate(now)))
	if err != nil {
		return nil, err
	}
	dates := make([]ShanghaiDate, days)
	for index := range dates {
		dates[index] = shanghaiDate(today.AddDate(0, 0, index))
	}
	return dates, nil
}

func windowEnd(now time.Time, days int) (time.Time, error) {
	start, err := parseShanghaiDate(string(shanghaiDate(now)))
	if err != nil {
		return time.Time{}, err
	}
	return start.AddDate(0, 0, days).UTC(), nil
}

// perDayUnits 返回每天生效的邮箱单元数（基础 1 加上已兑换邮箱组）与发送
// 单元数（已兑换发送组）。同一次兑换动作中的每个码共享一组，因此每个组
// 只计一次。
func perDayUnits(redemptions []domain.UnitRedemption, dates []ShanghaiDate) (map[ShanghaiDate]int, map[ShanghaiDate]int) {
	mailboxUnits := make(map[ShanghaiDate]int, len(dates))
	sendingUnits := make(map[ShanghaiDate]int, len(dates))
	for _, date := range dates {
		mailboxUnits[date] = 1
	}
	seen := make(map[string]bool)
	for _, redemption := range redemptions {
		if seen[redemption.RedemptionGroup] {
			continue
		}
		seen[redemption.RedemptionGroup] = true
		if redemption.Units < 1 || redemption.StartDate == nil || redemption.EndDate == nil {
			continue
		}
		for date := range mailboxUnits {
			// 窗口覆盖 [start, end)：day >= start && day < end。
			if shanghai.Covers(string(date), *redemption.StartDate, *redemption.EndDate) {
				if redemption.Purpose == domain.UnitPurposeMailbox {
					mailboxUnits[date] += redemption.Units
				} else {
					sendingUnits[date] += redemption.Units
				}
			}
		}
	}
	return mailboxUnits, sendingUnits
}

// validateWindowCapacity 检查兑换窗口的每日并发上限，并确保批次到期时间
// 不超过 30 天生命周期上限。它返回本次兑换后的批次到期时间（最近一次兑换
// 窗口的结束时间；首次兑换则为本次窗口结束时间）。
func (s *CapacityService) validateWindowCapacity(existing []domain.UnitRedemption, request CapacityRequest, batch domain.Batch, mailboxCount int, now time.Time) (time.Time, error) {
	dates, err := windowDates(now, request.Days)
	if err != nil {
		return time.Time{}, ErrCapacityRequestInvalid
	}
	end, err := windowEnd(now, request.Days)
	if err != nil {
		return time.Time{}, ErrCapacityRequestInvalid
	}
	startDate := string(shanghaiDate(now))
	endDate := string(shanghaiDate(end))
	combined := make([]domain.UnitRedemption, 0, len(existing)+2)
	combined = append(combined, existing...)
	if request.MailboxUnits > 0 {
		combined = append(combined, domain.UnitRedemption{
			Purpose: domain.UnitPurposeMailbox, RedemptionGroup: "request-mailbox",
			StartDate: &startDate, EndDate: &endDate, Units: request.MailboxUnits,
		})
	}
	if request.SendingUnits > 0 {
		combined = append(combined, domain.UnitRedemption{
			Purpose: domain.UnitPurposeSending, RedemptionGroup: "request-sending",
			StartDate: &startDate, EndDate: &endDate, Units: request.SendingUnits,
		})
	}
	mailboxUnits, sendingUnits := perDayUnits(combined, dates)
	for _, date := range dates {
		if mailboxUnits[date] > maxMailboxUnits || mailboxUnits[date]*formalMailboxCount > maxMailboxes {
			return time.Time{}, ErrCapacityRejected
		}
		if sendingUnits[date] > s.policy.MaxSendingMultiplier-1 {
			return time.Time{}, ErrCapacityRejected
		}
	}
	if mailboxCount+request.MailboxUnits*formalMailboxCount > maxMailboxes {
		return time.Time{}, ErrCapacityRejected
	}
	newExpiry := end
	for _, redemption := range existing {
		if redemption.EndDate == nil {
			continue
		}
		if parsed, err := parseShanghaiDate(*redemption.EndDate); err == nil {
			if candidate := parsed.UTC(); candidate.After(newExpiry) {
				newExpiry = candidate
			}
		}
	}
	if newExpiry.After(batch.CreatedAt.Add(maxRentalDays * 24 * time.Hour)) {
		return time.Time{}, ErrCapacityRejected
	}
	return newExpiry, nil
}
