// Package shanghai 集中实现 service、mail 与 store 层共用的 Asia/Shanghai
// 日历日期工具，让营业日时区只定义一次。
package shanghai

import (
	"fmt"
	"time"
	_ "time/tzdata"
)

// DateLayout 是规范日历日期格式。
const DateLayout = "2006-01-02"

// Location 是邮箱生命周期与配额的营业日时区。
var Location = mustLoadLocation()

func mustLoadLocation() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(fmt.Sprintf("load required Asia/Shanghai timezone: %v", err))
	}
	return location
}

// Date 把时刻格式化为 Asia/Shanghai 日历日期。
func Date(instant time.Time) string {
	return instant.In(Location).Format(DateLayout)
}

// ParseDate 解析 Asia/Shanghai 时区的规范 YYYY-MM-DD 日期，并拒绝非规范
// 输入，例如 "2026-8-1" 或 "2026-02-30"。
func ParseDate(value string) (time.Time, error) {
	parsed, err := time.ParseInLocation(DateLayout, value, Location)
	if err != nil || parsed.Format(DateLayout) != value {
		return time.Time{}, fmt.Errorf("invalid Shanghai date %q", value)
	}
	return parsed, nil
}

// DayStart 返回该时刻所在日历日的 Asia/Shanghai 零点。
func DayStart(instant time.Time) time.Time {
	local := instant.In(Location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Location)
}

// Covers 报告租用窗口 [start, end) 是否包含 day。三个值都是规范 YYYY-MM-DD
// 日期，因此字符串比较即按时间顺序。
func Covers(day, start, end string) bool {
	return day >= start && day < end
}
