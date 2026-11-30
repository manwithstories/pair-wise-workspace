package sample

import (
	"medialine/internal/index"
)

// HitQueries 用成功运行产出的索引派生查询点，全部为真实索引 PTS（必然命中）。
// 取值完全来自生成样例的实际索引，用于计算随机访问命中率。
func HitQueries(ix *index.Index) []int64 {
	q := make([]int64, 0, ix.Len())
	for _, e := range ix.Entries {
		q = append(q, e.PTS)
	}
	return q
}

// OutOfBoundsQuery 返回落在索引覆盖范围之外的一个查询点，
// 用于验证越界随机访问回退到最近有效关键帧并报告误差。
func OutOfBoundsQuery(ix *index.Index) int64 {
	return ix.Entries[ix.Len()-1].PTS + 1000
}
