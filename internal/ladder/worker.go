// Package ladder 以有界并发独立处理多档表示层，每档故障互不影响。
package ladder

import (
	"sync"

	"bcastq/internal/avc"
	"bcastq/internal/gop"
	"bcastq/internal/media"
)

// MaxConcurrency 是表示层并发的硬上限，防止清单声明过多档位耗尽资源。
const MaxConcurrency = 32

// Representation 是一档表示层的分析输入。
type Representation struct {
	Name       string // 供应商编码（档位标识）
	Timescale  uint32
	Common     media.Rat
	Samples    []gop.Sample
	AVC        map[int]*avc.SampleReport // 逐样本 AVC 核验（Idx -> 报告）
	SyncExpect []avc.SyncExpectation
}

// Result 是单档处理产物。
type Result struct {
	Name        string
	GOP         *gop.Report
	Faults      media.Faults
	FirstPTS    int64 // 公共时基首帧 PTS
	LastPTS     int64 // 公共时基末帧 PTS
	SyncTicks   []int64
	SampleCount int
}

// Process 对单档执行 AVC 同步帧核验与 GOP 分析，返回独立结果。
// 该函数无共享状态，可安全并发调用。
func Process(rep Representation) *Result {
	r := &Result{Name: rep.Name, SampleCount: len(rep.Samples)}
	if len(rep.Samples) > 0 {
		r.FirstPTS = rep.Samples[0].StartTick
		r.LastPTS = rep.Samples[len(rep.Samples)-1].EndTick
	}
	for _, s := range rep.Samples {
		if s.IsSync {
			r.SyncTicks = append(r.SyncTicks, s.StartTick)
		}
	}
	// AVC 样本级故障汇总。
	nalFault := make(map[int]bool)
	for idx, rep2 := range rep.AVC {
		for _, f := range rep2.Faults {
			r.Faults = append(r.Faults, f)
			if f.Code == media.FaultNALLengthInvalid {
				nalFault[idx] = true
			}
		}
	}
	// 同步帧声明冲突核验。
	conflicts := avc.VerifySyncFrames(rep.AVC, rep.SyncExpect)
	conflictIdx := make(map[int]bool)
	for _, f := range conflicts {
		r.Faults = append(r.Faults, f)
		if f.SampleIdx >= 0 {
			conflictIdx[f.SampleIdx] = true
		}
	}
	// 把 NAL 故障标记回 GOP 输入视图。
	for i := range rep.Samples {
		if nalFault[rep.Samples[i].Idx] {
			rep.Samples[i].NALFault = true
		}
	}
	r.GOP = gop.Analyze(rep.Samples, rep.Common, conflictIdx)
	return r
}

// Run 以有界并发处理全部表示层。返回与输入同序的结果切片；单档 panic
// 被回收为 INVARIANT 故障，不拖垮整批。并发超过 MaxConcurrency 时报错。
func Run(reps []Representation, concurrency int) ([]*Result, media.Faults) {
	if concurrency <= 0 {
		concurrency = 1
	}
	if concurrency > MaxConcurrency {
		return nil, media.Faults{media.NewFault(media.FaultLimitExceeded,
			"concurrency %d exceeds max %d", concurrency, MaxConcurrency)}
	}
	if len(reps) > MaxConcurrency {
		return nil, media.Faults{media.NewFault(media.FaultLimitExceeded,
			"representations %d exceed max %d", len(reps), MaxConcurrency)}
	}
	results := make([]*Result, len(reps))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, rep := range reps {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, rep Representation) {
			defer wg.Done()
			defer func() {
				<-sem
				if rec := recover(); rec != nil {
					results[i] = &Result{
						Name: rep.Name,
						Faults: media.Faults{media.NewFault(media.FaultInvariant,
							"worker panic: %v", rec)},
					}
				}
			}()
			results[i] = Process(rep)
		}(i, rep)
	}
	wg.Wait()
	return results, nil
}
