package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	"bcastq/internal/media"
)

// hashHex 返回字节的 SHA-256 十六进制摘要，与 resume.HashBytes 同算法，
// 保证检查点与溯源记录的哈希口径一致。
func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hashFile 计算文件的 SHA-256 摘要。
func hashFile(path string) (string, *media.Fault) {
	f, err := os.Open(path)
	if err != nil {
		return "", media.NewFault(media.FaultIO, "hash open %s: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", media.NewFault(media.FaultIO, "hash read %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
