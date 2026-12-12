// Package util 存放跨包共享的无状态小工具（原先在 market/execution 各有一份复制）。
package util

import "strconv"

// ParseFloat 字符串转 float64，失败返回 0（币安行情/订单字段的防御式解析惯例）。
func ParseFloat(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }

// Trunc 截断字符串至多 n 字节（错误信息/日志展示用）。
func Trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
