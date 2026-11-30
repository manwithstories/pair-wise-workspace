// Command medialine 提供媒体时间线恢复流水线的终端入口。
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"medialine/internal/pipeline"
	"medialine/internal/sample"
	"medialine/internal/segment"
	"medialine/internal/timeline"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		code := runDemo(os.Args[2:])
		os.Exit(code)
	case "help", "-h", "--help":
		usage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "用法: medialine demo --seed <int> [--faults all|reorder_dup,wrap,...]")
}

type demoFlags struct {
	seed   int64
	faults string
}

func parseFlags(args []string) (demoFlags, error) {
	f := demoFlags{seed: 17, faults: "all"}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--seed":
			i++
			if i >= len(args) {
				return f, fmt.Errorf("--seed 缺少取值")
			}
			if _, err := fmt.Sscanf(args[i], "%d", &f.seed); err != nil {
				return f, fmt.Errorf("--seed 非法整数 %q", args[i])
			}
		case "--faults":
			i++
			if i >= len(args) {
				return f, fmt.Errorf("--faults 缺少取值")
			}
			f.faults = args[i]
		default:
			return f, fmt.Errorf("未知参数 %q", args[i])
		}
	}
	return f, nil
}

func runDemo(args []string) int {
	flags, err := parseFlags(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数错误: %v\n", err)
		return 2
	}
	datasets := selectFaults(sample.BuildAll(flags.seed), flags.faults)
	if len(datasets) == 0 {
		fmt.Fprintln(os.Stderr, "未选择任何异常样例")
		return 2
	}

	fmt.Printf("medialine demo seed=%d faults=%s\n", flags.seed, flags.faults)

	// 往返序列化：全部数据集都应成功。
	roundtrips, roundOK := 0, 0
	for i := range datasets {
		roundtrips++
		if _, err := timeline.Roundtrip(datasets[i].Timeline); err != nil {
			fmt.Printf("  [roundtrip] %s 失败: %v\n", datasets[i].Fault, err)
			continue
		}
		roundOK++
	}
	roundtripRate := float64(roundOK) / float64(roundtrips)

	var (
		recovered   int
		recoverable int
		errors      int
		totalSegs   int
		hashMatch   int
		queryTotal  int
		queryHits   int
	)

	for i := range datasets {
		ds := datasets[i]
		cpDir := filepath.Join(os.TempDir(), "medialine-cp", string(ds.Fault))
		cfg := pipeline.Config{
			Timeline: ds.Timeline, Packets: ds.Packets,
			AudioTarget: ds.Target, CheckpointDir: cpDir,
		}
		res, err := pipeline.Run(cfg)
		if err != nil {
			// 仅预期的不可恢复样例计入 errors（输入类错误，退出码语义为拒绝）。
			if timeline.IsInternal(err) && err != pipeline.ErrInterrupted {
				fmt.Printf("  [internal] %s: %v\n", ds.Fault, err)
				return 1
			}
			errors++
			fmt.Printf("  [reject ] %-15s %s -> %v\n", ds.Fault, ds.Name, err)
			continue
		}

		recoverable++
		// 独立核验本数据集全部片段哈希。
		var segs []segment.Segment
		for ti := range ds.Timeline.Tracks {
			segs = append(segs, pipeline.ExportSegments(&ds.Timeline.Tracks[ti])...)
		}
		matched, mismatch, vErr := segment.VerifySet(segs, res.Hashes)
		if vErr != nil {
			fmt.Printf("  [internal] 哈希核验 %s: %v\n", ds.Fault, vErr)
			return 1
		}
		totalSegs += len(segs)
		hashMatch += matched
		if len(mismatch) > 0 {
			fmt.Printf("  [hash   ] %s 不匹配片段: %v\n", ds.Fault, mismatch)
		}

		// 随机访问：全部查询点取自真实索引 PTS（计入命中率）。
		queries := sample.HitQueries(res.Index)
		for _, q := range queries {
			queryTotal++
			r, qErr := res.Index.Query(q)
			if qErr != nil {
				fmt.Printf("  [internal] 查询 %s: %v\n", ds.Fault, qErr)
				return 1
			}
			if r.Hit {
				queryHits++
			}
		}
		// 越界查询独立验证：必须回退到最近有效关键帧并给出误差，不计入命中率。
		obq := sample.OutOfBoundsQuery(res.Index)
		obr, qErr := res.Index.Query(obq)
		if qErr != nil || !obr.OutOfRange || obr.Error <= 0 {
			fmt.Printf("  [internal] 越界查询回退异常 %s: res=%+v err=%v\n", ds.Fault, obr, qErr)
			return 1
		}
		fmt.Printf("  [ok     ] %-15s %s segs=%d hash=%d/%d\n",
			ds.Fault, ds.Name, len(segs), matched, len(segs))
	}

	// 检查点恢复演示：在可恢复样例上注入一次中断再恢复，验证幂等产物。
	if _, ok := demonstrateCheckpoint(datasets); !ok {
		return 1
	}
	// recovered = 成功跑完恢复流水线的数据集数；分母为全部批次（含被拒绝的失败批次）。
	recovered = recoverable
	totalBatches := len(datasets)

	indexHitRate := 0.0
	if queryTotal > 0 {
		indexHitRate = float64(queryHits) / float64(queryTotal)
	}

	fmt.Println("--- summary ---")
	fmt.Printf("roundtrip_rate=%.3f\n", roundtripRate)
	fmt.Printf("index_hit_rate=%.3f\n", indexHitRate)
	fmt.Printf("segments=%d\n", totalSegs)
	fmt.Printf("hash_match=%d/%d\n", hashMatch, totalSegs)
	fmt.Printf("recovered=%d/%d\n", recovered, totalBatches)
	fmt.Printf("errors=%d\n", errors)

	// 硬性验收断言仅针对全量四类异常（--faults all）；子集模式仅展示统计。
	if flags.faults == "all" {
		if err := assertAcceptance(roundtripRate, indexHitRate, totalSegs, hashMatch,
			recovered, totalBatches, errors); err != nil {
			fmt.Fprintf(os.Stderr, "验收未通过: %v\n", err)
			return 1
		}
	}
	return 0
}

// demonstrateCheckpoint 对首个可恢复数据集执行“中断-恢复”，确认恢复后产物与完整运行一致。
// 返回恢复的数据集数量（演示中为 1）与是否成功。
func demonstrateCheckpoint(datasets []sample.Dataset) (int, bool) {
	for i := range datasets {
		ds := datasets[i]
		if !ds.Recoverable {
			continue
		}
		cpDir := filepath.Join(os.TempDir(), "medialine-cp-demo", string(ds.Fault))
		_ = os.RemoveAll(cpDir)
		interrupt := pipeline.Config{
			Timeline: ds.Timeline, Packets: ds.Packets, AudioTarget: ds.Target,
			CheckpointDir: cpDir, FailAfter: pipeline.StageRepair,
		}
		if _, err := pipeline.Run(interrupt); err != pipeline.ErrInterrupted {
			fmt.Printf("  [checkpoint] 未按预期中断: %v\n", err)
			return 0, false
		}
		resume := pipeline.Config{
			Timeline: ds.Timeline, Packets: ds.Packets, AudioTarget: ds.Target,
			CheckpointDir: cpDir,
		}
		res, err := pipeline.Run(resume)
		if err != nil || !res.Recovered {
			fmt.Printf("  [checkpoint] 恢复失败: %v\n", err)
			return 0, false
		}
		fresh, err := pipeline.Run(pipeline.Config{
			Timeline: ds.Timeline, Packets: ds.Packets, AudioTarget: ds.Target,
			CheckpointDir: filepath.Join(os.TempDir(), "medialine-cp-fresh", string(ds.Fault)),
		})
		if err != nil {
			fmt.Printf("  [checkpoint] 对照运行失败: %v\n", err)
			return 0, false
		}
		if !equalHashes(res.Hashes, fresh.Hashes) || res.Index.Len() != fresh.Index.Len() {
			fmt.Println("  [checkpoint] 恢复产物与完整运行不一致")
			return 0, false
		}
		fmt.Printf("  [checkpoint] %s 中断后恢复，索引/哈希与完整运行一致\n", ds.Fault)
		return 1, true
	}
	return 0, true
}

func equalHashes(a, b []segment.Hash) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func assertAcceptance(roundtrip, hitRate float64, segs, hashMatch,
	recovered, totalBatches, errors int) error {
	if roundtrip < 1.0 {
		return fmt.Errorf("roundtrip_rate=%.3f 低于 1.000", roundtrip)
	}
	if hitRate < 0.990 {
		return fmt.Errorf("index_hit_rate=%.3f 低于 0.990", hitRate)
	}
	if segs != 12 || hashMatch != 12 {
		return fmt.Errorf("片段哈希不完整 segs=%d match=%d", segs, hashMatch)
	}
	if recovered != 3 || totalBatches != 4 {
		return fmt.Errorf("恢复计数异常 recovered=%d total=%d", recovered, totalBatches)
	}
	if errors != 1 {
		return fmt.Errorf("errors=%d，期望 1", errors)
	}
	return nil
}

func selectFaults(all []sample.Dataset, want string) []sample.Dataset {
	if want == "all" {
		return all
	}
	chosen := map[string]bool{}
	for _, f := range splitCSV(want) {
		chosen[f] = true
	}
	var out []sample.Dataset
	for _, ds := range all {
		if chosen[string(ds.Fault)] {
			out = append(out, ds)
		}
	}
	return out
}

func splitCSV(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}
