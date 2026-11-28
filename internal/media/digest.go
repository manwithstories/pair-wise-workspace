package media

import (
	"crypto/sha256"
	"encoding/hex"
)

// DigestBytes returns the lowercase hex sha256 of raw input bytes. It is the
// single source of truth binding derived artifacts to their exact input.
func DigestBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SourceDigestFor builds a digest record including the normalization key
// that derived content must be re-validated against on every cache hit.
func SourceDigestFor(path string, raw []byte, normKey string) SourceDigest {
	return SourceDigest{
		Path:             path,
		SHA256:           DigestBytes(raw),
		Size:             int64(len(raw)),
		NormalizationKey: normKey,
	}
}
