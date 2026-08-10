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

// perDayUnits returns, for each date, the active mailbox units (base 1 plus
// redeemed mailbox groups) and sending units (redeemed sending groups). Every
// code of one redemption action shares a group, so groups are counted once.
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
			// The window covers [start, end): day >= start && day < end.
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

// validateWindowCapacity checks per-day concurrency caps for the redemption
// window and that the batch expiry never exceeds the 30-day lifetime cap. It
// returns the batch expiry after this redemption (the latest redemption
// window end, or the window end for the first redemption).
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
