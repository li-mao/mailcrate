package service

import "time"

// windowEnd 返回从上海今天起的 days 天后的零点（UTC 表示）。
func windowEnd(now time.Time, days int) (time.Time, error) {
	start, err := parseShanghaiDate(string(shanghaiDate(now)))
	if err != nil {
		return time.Time{}, err
	}
	return start.AddDate(0, 0, days).UTC(), nil
}
