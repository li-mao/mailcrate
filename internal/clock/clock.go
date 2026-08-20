// Package clock 为生产代码与测试提供 UTC 时间源。
package clock

import "time"

// Clock 提供当前 UTC 时间。
type Clock interface {
	Now() time.Time
}

// System 从系统时钟读取当前时间。
type System struct{}

// Now 返回当前 UTC 时间。
func (System) Now() time.Time {
	return time.Now().UTC()
}

// Fixed 始终返回 Value，并规范化为 UTC。
type Fixed struct {
	Value time.Time
}

// Now 返回固定的 UTC 时间。
func (f Fixed) Now() time.Time {
	return f.Value.UTC()
}
