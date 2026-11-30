package index

import (
	"sort"

	"medialine/internal/timeline"
)

// QueryResult 是一次随机访问查询的结果。
type QueryResult struct {
	// Entry 为返回的关键帧：命中即精确项，越界/未命中为最近有效关键帧。
	Entry Entry
	// Error 为目标 PTS 与返回关键帧之间的偏差（绝对值，ticks）。
	Error int64
	// Hit 表示是否精确命中关键帧。
	Hit bool
	// OutOfRange 表示查询点落在索引覆盖范围之外。
	OutOfRange bool
}

// Query 在索引上执行随机访问。
// 越界查询不报错，而是返回最近有效关键帧并置 OutOfRange 与 Error。
func (ix *Index) Query(pts int64) (QueryResult, error) {
	if len(ix.Entries) == 0 {
		return QueryResult{}, timeline.NewInternalError("", "", "在空索引上执行随机访问")
	}
	if pts < 0 {
		return QueryResult{
			Entry: ix.Entries[0], Error: ix.Entries[0].PTS - pts, OutOfRange: true,
		}, nil
	}
	first, last := ix.Entries[0].PTS, ix.Entries[len(ix.Entries)-1].PTS
	if pts < first {
		return QueryResult{Entry: ix.Entries[0], Error: first - pts, OutOfRange: true}, nil
	}
	if pts > last {
		return QueryResult{Entry: ix.Entries[len(ix.Entries)-1], Error: pts - last, OutOfRange: true}, nil
	}

	// 范围之内：找 PTS <= 查询点的最后一项；精确相等即命中。
	i := sort.Search(len(ix.Entries), func(i int) bool { return ix.Entries[i].PTS > pts }) - 1
	cand := ix.Entries[i]
	if cand.PTS == pts {
		return QueryResult{Entry: cand, Error: 0, Hit: true}, nil
	}
	// 未命中：在前后关键帧中选距离更近者，等距时取靠前项（确定性）。
	next := ix.Entries[i+1]
	if next.PTS-pts < pts-cand.PTS {
		return QueryResult{Entry: next, Error: next.PTS - pts}, nil
	}
	return QueryResult{Entry: cand, Error: pts - cand.PTS}, nil
}

// HitRate 对一组查询点计算精确命中率，用于演示与核验。
func (ix *Index) HitRate(queryPTS []int64) (float64, error) {
	if len(queryPTS) == 0 {
		return 0, nil
	}
	hits := 0
	for _, q := range queryPTS {
		res, err := ix.Query(q)
		if err != nil {
			return 0, err
		}
		if res.Hit {
			hits++
		}
	}
	return float64(hits) / float64(len(queryPTS)), nil
}
