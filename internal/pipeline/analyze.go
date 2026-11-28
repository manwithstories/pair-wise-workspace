// Package pipeline 把盒解析、AVC 核验、GOP 分析、多档并发、时钟汇合、
// 再封装与溯源串联为单档可运行的处理流程。
package pipeline

import (
	"os"

	"bcastq/internal/avc"
	"bcastq/internal/clock"
	"bcastq/internal/gop"
	"bcastq/internal/isobmff"
	"bcastq/internal/ladder"
	"bcastq/internal/media"
)

// Config 是一次处理的稳定配置（其哈希进入检查点）。
type Config struct {
	MaxDriftTick int64             `json:"max_drift_tick"`
	Concurrency  int               `json:"concurrency"`
	LengthSize   int               `json:"nal_length_size"`
	Limits       isobmff.Limits    `json:"limits"`
	Targets      map[string]int64  `json:"target_bps"`
}

// Input 描述一档待处理表示层。
type Input struct {
	Name       string
	Path       string
	TargetBPS  int64
}

// RepOutcome 是单档处理的完整结果，供报告与再封装消费。
type RepOutcome struct {
	Name        string
	Path        string
	SourceHash  string
	Result      *isobmff.Result
	Track       *isobmff.Track
	Timeline    *isobmff.Timeline
	Common      media.Rat
	Ladder      *ladder.Result
	Faults      media.Faults
	SampleData  [][]byte // 逐样本字节（已从 mdat 读出）
	TargetBPS   int64
	ActualBPS   int64
	Deviation   float64
}

// ResultPath 返回源素材路径，供再封装阶段重新打开。
func (o *RepOutcome) ResultPath() string { return o.Path }

// AnalyzeOne 对单个素材执行到“时钟汇合前”的全部分析步骤。
// 不写任何输出文件，纯读 + 计算，便于测试与并发复用。
func AnalyzeOne(path string, common media.Rat, lengthSize int, limits isobmff.Limits) (*RepOutcome, media.Faults) {
	out := &RepOutcome{Common: common, Name: path, Path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, media.Faults{media.NewFault(media.FaultIO, "read %s: %v", path, err)}
	}
	out.SourceHash = hashHex(data)
	f, err := os.Open(path)
	if err != nil {
		return nil, media.Faults{media.NewFault(media.FaultIO, "open %s: %v", path, err)}
	}
	defer f.Close()
	res, werr := isobmff.Walk(f, limits)
	if werr != nil {
		return nil, media.Faults{werr.(*media.Fault)}
	}
	out.Result = res
	out.Faults = append(out.Faults, res.Faults...)
	track := res.VideoTrack()
	if track == nil {
		return out, append(out.Faults, media.NewFault(media.FaultArgument, "no AVC video track in %s", path))
	}
	out.Track = track
	rangeFaults, _ := track.BuildSampleRanges(res.Mdats, limits)
	out.Faults = append(out.Faults, rangeFaults...)
	tl, tlFaults := track.BuildTimeline()
	out.Faults = append(out.Faults, tlFaults...)
	if tl == nil {
		return out, out.Faults
	}
	out.Timeline = tl
	samples, avcReports, syncExpect, readFaults := buildSamples(data, track, tl, common, lengthSize)
	out.Faults = append(out.Faults, readFaults...)
	out.SampleData = readSampleBytes(data, track)
	rep := ladder.Representation{
		Name: path, Timescale: track.Timescale, Common: common,
		Samples: samples, AVC: avcReports, SyncExpect: syncExpect,
	}
	out.Ladder = ladder.Process(rep)
	out.Faults = append(out.Faults, out.Ladder.Faults...)
	computeBitrate(out)
	return out, out.Faults
}

// buildSamples 装配 GOP 输入、AVC 报告与 stss 同步期望（时间换算到公共时基）。
func buildSamples(data []byte, track *isobmff.Track, tl *isobmff.Timeline,
	common media.Rat, lengthSize int) ([]gop.Sample, map[int]*avc.SampleReport, []avc.SyncExpectation, media.Faults) {
	var faults media.Faults
	n := track.SampleCount
	samples := make([]gop.Sample, n)
	reports := map[int]*avc.SampleReport{}
	syncDeclared := map[int]bool{}
	if track.Stss != nil {
		for _, oneBased := range track.Stss.SampleNumber {
			if int(oneBased) >= 1 && int(oneBased) <= n {
				syncDeclared[int(oneBased)-1] = true
			}
		}
	}
	var expect []avc.SyncExpectation
	for i := 0; i < n; i++ {
		r := track.SampleRanges[i]
		startTick, err := tl.ToCommon(tl.Samples[i].PTS, common)
		if err != nil {
			faults = append(faults, media.NewFault(media.FaultTimescaleInvalid,
				"sample %d PTS scale: %v", i, err).WithSample(i))
			startTick = 0
		}
		endTick, err := tl.ToCommon(tl.Samples[i].DTS+int64(sttsDelta(track, i)), common)
		if err != nil {
			endTick = startTick
		}
		sampleBytes := sliceRange(data, r)
		rep := avc.InspectSample(i, sampleBytes, lengthSize)
		reports[i] = rep
		samples[i] = gop.Sample{
			Idx: i, IsSync: syncDeclared[i], HasIDR: rep.HasIDR,
			StartTick: startTick, EndTick: endTick,
			FileStart: r.Start, FileEnd: r.End,
			NALFault: rep.Faults.HasCode(media.FaultNALLengthInvalid),
		}
		expect = append(expect, avc.SyncExpectation{
			SampleIdx: i, DeclaredIDR: syncDeclared[i], FileOffset: r.Start,
			StartTicks: startTick, EndTicks: endTick,
		})
	}
	return samples, reports, expect, faults
}

// FanIn 对多档结果执行共享时钟汇合，返回裁决与故障。
func FanIn(outcomes []*RepOutcome, common media.Rat, maxDrift int64) (*clock.Verdict, media.Faults) {
	bounds := make([]clock.Boundary, 0, len(outcomes))
	for _, o := range outcomes {
		if o.Ladder == nil {
			continue
		}
		bounds = append(bounds, clock.Boundary{
			Name: o.Name, FirstPTS: o.Ladder.FirstPTS, LastPTS: o.Ladder.LastPTS,
			SyncTicks: o.Ladder.SyncTicks,
		})
	}
	return clock.FanIn(bounds, common, maxDrift)
}

func sttsDelta(track *isobmff.Track, i int) uint32 {
	if track.Stts == nil {
		return 0
	}
	idx := 0
	for _, e := range track.Stts.Entries {
		if i < idx+int(e.SampleCount) {
			return e.SampleDelta
		}
		idx += int(e.SampleCount)
	}
	return track.Stts.Entries[len(track.Stts.Entries)-1].SampleDelta
}

func sliceRange(data []byte, r isobmff.ByteRange) []byte {
	if r.Start < 0 || r.End > int64(len(data)) || r.Start >= r.End {
		return nil
	}
	return data[r.Start:r.End]
}

func readSampleBytes(data []byte, track *isobmff.Track) [][]byte {
	out := make([][]byte, track.SampleCount)
	for i, r := range track.SampleRanges {
		out[i] = sliceRange(data, r)
	}
	return out
}
