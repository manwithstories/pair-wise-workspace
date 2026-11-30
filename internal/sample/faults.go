package sample

import (
	"medialine/internal/pipeline"
	"medialine/internal/timeline"
)

// rng 是确定性 LCG，保证同种子生成完全一致的样例。
type rng struct {
	state uint64
}

func newRNG(seed int64) *rng {
	s := uint64(seed)
	if s == 0 {
		s = 0x9e3779b97f4a7c15
	}
	return &rng{state: s}
}

// Intn 返回 [0,n) 内的确定性整数。
func (r *rng) Intn(n int) int {
	if n <= 0 {
		return 0
	}
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return int((r.state >> 33) % uint64(n))
}

// mainTrackID 返回某数据集主视频轨 ID。
func mainTrackID(tag string) string { return "v-main-" + tag }

// fillColors 给全部视频轨剪辑补齐色彩元数据（可继承、无同轨冲突）。
func fillColors(tl *timeline.Timeline, tag string) {
	for ti := range tl.Tracks {
		tr := &tl.Tracks[ti]
		if tr.Kind != timeline.KindVideo {
			continue
		}
		isMain := tr.ID == mainTrackID(tag)
		for ci := range tr.Clips {
			c := &tr.Clips[ci]
			if isMain {
				c.Color = timeline.ColorMeta{Range: "limited", Primaries: "bt709", Transfer: "sdr"}
			} else {
				// 叠加轨只声明部分字段，其余从 main 继承。
				c.Color = timeline.ColorMeta{Transfer: "sdr"}
			}
		}
	}
}

// monotonicPackets 生成沿剪辑边界推进的单调包序列。
func monotonicPackets(r *rng, tag string, tl *timeline.Timeline) []timeline.Packet {
	tr := tl.Track(mainTrackID(tag))
	var pkts []timeline.Packet
	seq := 0
	for ci := range tr.Clips {
		c := &tr.Clips[ci]
		// 每个剪辑 4 个均匀分布的包。
		for k := 0; k < 4; k++ {
			pts := c.Start + (c.End-c.Start)*int64(k)/4
			pkts = append(pkts, timeline.Packet{
				Seq: seq, PTS: pts, Size: 128 + r.Intn(64), Source: c.Source,
				Cross: k == 3 && ci < len(tr.Clips)-1,
			})
			seq++
		}
	}
	return pkts
}

// buildReorderDup：乱序 + 重复包，可经排序去重恢复。
func buildReorderDup(seed int64) Dataset {
	tag := "rd"
	tl := baseTimeline(seed, tag)
	fillColors(tl, tag)
	r := newRNG(seed + 1)
	pkts := monotonicPackets(r, tag, tl)
	// 交换相邻位置制造乱序。
	pkts[1], pkts[2] = pkts[2], pkts[1]
	// 复制一个包并标记 Dup。
	dup := pkts[4]
	dup.Dup = true
	pkts = append(pkts, dup)
	return Dataset{
		Name: "乱序重复包", Fault: FaultReorderDup, Recoverable: true,
		Timeline: tl, Packets: pipeline.PacketMap{mainTrackID(tag): pkts},
		Target: defaultTarget(), Queries: buildQueries(tl, tag),
	}
}

// buildWrap：时间戳在中段发生一次 2^33 回绕，可按周期抬升恢复。
func buildWrap(seed int64) Dataset {
	tag := "wr"
	tl := baseTimeline(seed, tag)
	fillColors(tl, tag)
	r := newRNG(seed + 2)
	pkts := monotonicPackets(r, tag, tl)
	// 让回绕前的包接近周期边界，回绕后回到低 33 位。
	for i := range pkts {
		if i < len(pkts)/2 {
			pkts[i].PTS = timeline.WrapMod - int64(len(pkts)/2-i)*1000
		} else {
			pkts[i].PTS = int64(i-len(pkts)/2) * 1000
		}
	}
	return Dataset{
		Name: "时间戳回绕", Fault: FaultWrap, Recoverable: true,
		Timeline: tl, Packets: pipeline.PacketMap{mainTrackID(tag): pkts},
		Target: defaultTarget(), Queries: buildQueries(tl, tag),
	}
}

// buildCrossClip：采样块跨越剪辑点，修复阶段按剪辑边界切分仍可恢复。
func buildCrossClip(seed int64) Dataset {
	tag := "cc"
	tl := baseTimeline(seed, tag)
	fillColors(tl, tag)
	r := newRNG(seed + 3)
	pkts := monotonicPackets(r, tag, tl)
	// 显式标记跨剪辑点包并令其 PTS 落在边界内侧。
	tr := tl.Track(mainTrackID(tag))
	pi := 0
	for ci := 0; ci < len(tr.Clips)-1; ci++ {
		pkts[pi+3].Cross = true
		pkts[pi+3].PTS = tr.Clips[ci].End - 50
		pi += 4
	}
	return Dataset{
		Name: "采样块跨剪辑点", Fault: FaultCrossClip, Recoverable: true,
		Timeline: tl, Packets: pipeline.PacketMap{mainTrackID(tag): pkts},
		Target: defaultTarget(), Queries: buildQueries(tl, tag),
	}
}

// buildColorConflict：同轨剪辑色彩元数据冲突，无法在不丢数据下仲裁，必须失败。
func buildColorConflict(seed int64) Dataset {
	tag := "cf"
	tl := baseTimeline(seed, tag)
	fillColors(tl, tag)
	tr := tl.Track(mainTrackID(tag))
	// 制造同轨 range 冲突（limited vs full）。
	tr.Clips[1].Color.Range = "full"
	r := newRNG(seed + 4)
	pkts := monotonicPackets(r, tag, tl)
	return Dataset{
		Name: "冲突色彩元数据", Fault: FaultColor, Recoverable: false,
		Timeline: tl, Packets: pipeline.PacketMap{mainTrackID(tag): pkts},
		Target: defaultTarget(), Queries: buildQueries(tl, tag),
	}
}

// buildQueries 生成随机访问查询点：大部分命中关键帧/边界，少量为最近邻回退。
func buildQueries(tl *timeline.Timeline, tag string) []int64 {
	tr := tl.Track(mainTrackID(tag))
	var q []int64
	for ci := range tr.Clips {
		c := &tr.Clips[ci]
		q = append(q, c.Start) // 边界命中
		for _, off := range c.Keyframes {
			q = append(q, c.Start+off) // 关键帧命中
		}
		// 一个偏离关键帧的最近邻查询。
		q = append(q, c.Start+c.Keyframes[0]+120)
	}
	return q
}
