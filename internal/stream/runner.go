// Package stream 按索引流式执行帧处理：有界通道提供背压、限制内存；
// 周期检查点支持中断后从最近完整检查点续跑，重复执行产物哈希一致。
package stream

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"archive/internal/index"
)

// ErrInterrupt 表示执行被中断（如模拟崩溃），已提交帧不受影响。
var ErrInterrupt = errors.New("stream: 执行中断")

// Checkpoint 记录最近完整提交位置与累计哈希链状态。
type Checkpoint struct {
	Next     int64  `json:"next"`     // 下一待处理帧
	Hash     string `json:"hash"`     // 累计哈希链（hex）
	Failures int    `json:"failures"` // 累计失败帧数
}

// Options 流式执行参数。
type Options struct {
	TotalFrames     int64
	Chunk           int    // 背压缓冲大小（帧）
	CheckpointEvery int64  // 每多少帧写一次检查点
	CheckpointPath  string // 检查点文件路径，空则不写
	Resume          bool   // 是否从检查点续跑
	InterruptAt     int64  // >=0 时在该帧模拟中断
}

// Result 执行结果。
type Result struct {
	Processed   int64
	FinalHash   string
	Failures    int
	Interrupted bool
	ResumedFrom int64
	LatencyMs   []float64
}

// Handler 处理一帧，返回该帧产物哈希；错误不破坏已提交帧。
type Handler func(frame int64) (frameHash string, err error)

var hashSeed = []byte("archive-stream-v1")

func chainHash(state []byte, frameHash string) []byte {
	h := sha256.New()
	h.Write(state)
	h.Write([]byte(frameHash))
	return h.Sum(nil)
}

// Run 从检查点（如启用续跑）或起点流式处理全部帧。
func Run(opts Options, h Handler) (Result, error) {
	if opts.TotalFrames < 0 {
		return Result{}, fmt.Errorf("stream: 帧数非法 %d", opts.TotalFrames)
	}
	var res Result
	start := int64(0)
	state := append([]byte(nil), hashSeed...)
	if opts.Resume && opts.CheckpointPath != "" {
		if cp, err := LoadCheckpoint(opts.CheckpointPath); err == nil {
			start = cp.Next
			raw, err := hex.DecodeString(cp.Hash)
			if err != nil {
				return Result{}, fmt.Errorf("stream: 检查点哈希损坏: %w", err)
			}
			state = raw
			res.Failures = cp.Failures
			res.ResumedFrom = cp.Next
		}
	}
	chunk := opts.Chunk
	if chunk <= 0 {
		chunk = 16
	}
	every := opts.CheckpointEvery
	if every <= 0 {
		every = 100
	}

	type item struct {
		frame int64
		hash  string
		err   error
		ms    float64
	}
	jobs := make(chan int64, chunk)
	results := make(chan item, chunk)
	done := make(chan struct{})
	defer close(done)

	go func() { // 生产者：受有界通道背压
		defer close(jobs)
		for f := start; f < opts.TotalFrames; f++ {
			select {
			case jobs <- f:
			case <-done:
				return
			}
		}
	}()
	go func() { // 单工作者保序处理
		defer close(results)
		for f := range jobs {
			t0 := time.Now()
			hh, err := h(f)
			it := item{f, hh, err, float64(time.Since(t0).Microseconds()) / 1000}
			select {
			case results <- it:
			case <-done:
				return
			}
		}
	}()

	save := func(next int64) {
		if opts.CheckpointPath == "" {
			return
		}
		cp := Checkpoint{Next: next, Hash: hex.EncodeToString(state), Failures: res.Failures}
		_ = SaveCheckpoint(opts.CheckpointPath, cp)
	}

	for it := range results {
		if opts.InterruptAt >= 0 && it.frame == opts.InterruptAt {
			res.Interrupted = true
			res.FinalHash = hex.EncodeToString(state)
			return res, ErrInterrupt
		}
		if it.err != nil {
			res.Failures++
			it.hash = index.DigestBytes([]byte(fmt.Sprintf("failed:%d", it.frame)))
		}
		state = chainHash(state, it.hash)
		res.Processed++
		res.LatencyMs = append(res.LatencyMs, it.ms)
		if it.frame%every == 0 {
			save(it.frame + 1)
		}
	}
	save(opts.TotalFrames)
	res.FinalHash = hex.EncodeToString(state)
	return res, nil
}

// SaveCheckpoint 原子写入检查点（临时文件 + 重命名）。
func SaveCheckpoint(p string, cp Checkpoint) error {
	data, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadCheckpoint 读取检查点。
func LoadCheckpoint(p string) (Checkpoint, error) {
	var cp Checkpoint
	data, err := os.ReadFile(p)
	if err != nil {
		return cp, err
	}
	if err := json.Unmarshal(data, &cp); err != nil {
		return cp, fmt.Errorf("stream: 检查点损坏: %w", err)
	}
	return cp, nil
}
