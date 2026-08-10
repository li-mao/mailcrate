package service

import (
	"time"

	"github.com/limao/mailcrate/internal/shanghai"
)

// ShanghaiDate is a canonical calendar date in Asia/Shanghai.
type ShanghaiDate string

func shanghaiDate(instant time.Time) ShanghaiDate {
	return ShanghaiDate(shanghai.Date(instant))
}

func parseShanghaiDate(value string) (time.Time, error) {
	return shanghai.ParseDate(value)
}

func formalWindow(now time.Time) (createdAt, expiresAt time.Time, dates []ShanghaiDate) {
	createdAt = now.UTC()
	firstMidnight := shanghai.DayStart(now)
	dates = make([]ShanghaiDate, 7)
	for index := range dates {
		dates[index] = shanghaiDate(firstMidnight.AddDate(0, 0, index))
	}
	expiresAt = firstMidnight.AddDate(0, 0, len(dates)).UTC()
	return createdAt, expiresAt, dates
}
