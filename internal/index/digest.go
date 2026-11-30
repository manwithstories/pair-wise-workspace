// Package index 扫描输入文件并生成可复核索引；
// 输入摘要变化即判定旧索引失效并触发重建。
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// DigestBytes 返回内容的 SHA-256 十六进制摘要。
func DigestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DigestFile 流式计算文件的 SHA-256 十六进制摘要。
func DigestFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxFileSize+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
