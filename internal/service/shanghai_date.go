package service

import (
	"fmt"
	"time"
	_ "time/tzdata"
)

const shanghaiDateLayout = "2006-01-02"

// ShanghaiDate is a canonical calendar date in Asia/Shanghai.
type ShanghaiDate string

var shanghaiLocation = mustLoadShanghaiLocation()

func mustLoadShanghaiLocation() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(fmt.Sprintf("load required Asia/Shanghai timezone: %v", err))
	}
	return location
}

func shanghaiDate(instant time.Time) ShanghaiDate {
	return ShanghaiDate(instant.In(shanghaiLocation).Format(shanghaiDateLayout))
}

func parseShanghaiDate(value string) (time.Time, error) {
	parsed, err := time.ParseInLocation(shanghaiDateLayout, value, shanghaiLocation)
	if err != nil || parsed.Format(shanghaiDateLayout) != value {
		return time.Time{}, fmt.Errorf("invalid Shanghai date %q", value)
	}
	return parsed, nil
}

func formalWindow(now time.Time) (createdAt, expiresAt time.Time, dates []ShanghaiDate) {
	createdAt = now.UTC()
	localNow := now.In(shanghaiLocation)
	firstMidnight := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, shanghaiLocation)
	dates = make([]ShanghaiDate, 7)
	for index := range dates {
		dates[index] = shanghaiDate(firstMidnight.AddDate(0, 0, index))
	}
	expiresAt = firstMidnight.AddDate(0, 0, len(dates)).UTC()
	return createdAt, expiresAt, dates
}
