package scan

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// IndexVersion identifies the on-disk index schema. Bump it whenever the
// serialized shape changes so stale indexes are rejected rather than
// misread.
const IndexVersion = 1

// digestBuffer is the fixed read size used while hashing. Hashing never
// grows memory with input length.
const digestBuffer = 64 << 10

// Digest is the SHA-256 of the input bytes.
type Digest [sha256.Size]byte

func (d Digest) String() string { return hex.EncodeToString(d[:]) }

// ParseDigest decodes a 64-character hex digest.
func ParseDigest(s string) (Digest, error) {
	var d Digest
	b, err := hex.DecodeString(s)
	if err != nil {
		return d, err
	}
	if len(b) != sha256.Size {
		return d, fmt.Errorf("scan: digest is %d bytes, want %d", len(b), sha256.Size)
	}
	copy(d[:], b)
	return d, nil
}

// DigestInput hashes r from its current position to EOF using a bounded
// buffer and returns both the digest and the number of bytes read.
func DigestInput(r io.Reader) (Digest, int64, error) {
	h := sha256.New()
	buf := make([]byte, digestBuffer)
	n, err := io.CopyBuffer(h, r, buf)
	if err != nil {
		return Digest{}, n, err
	}
	var d Digest
	copy(d[:], h.Sum(nil))
	return d, n, nil
}

// ErrIndexStale is returned when an index does not match the input.
var ErrIndexStale = errors.New("scan: index does not match input")

// ErrIndexTruncated is returned when the index file itself is cut short.
var ErrIndexTruncated = errors.New("scan: index file truncated")

// ErrIndexVersion is returned when the index schema differs.
var ErrIndexVersion = errors.New("scan: index version mismatch")

// Index is the persisted digest-bound scan product: track sample tables,
// keyframe reports and the located faults found while scanning.
type Index struct {
	Version    int
	Input      string // hex digest
	InputBytes int64
	Tracks     []Track
	Keyframes  []KeyframeReport
	Faults     []SerializedFault
	// Damaged holds error-severity byte ranges, already merged.
	Damaged []Range
	// Recoverable is false when the scan could not reach the end of input.
	Complete bool
}

// Range is the JSON form of fault.ByteRange.
type Range struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}

// SerializedFault is the JSON form of fault.Fault without the wrapped error.
type SerializedFault struct {
	Kind      string `json:"kind"`
	TrackID   uint32 `json:"track_id,omitempty"`
	Handler   string `json:"handler,omitempty"`
	ByteStart uint64 `json:"byte_start"`
	ByteEnd   uint64 `json:"byte_end"`
	Micros    int64  `json:"micros,omitempty"`
	TimeValid bool   `json:"time_valid,omitempty"`
	Severity  string `json:"severity"`
	Message   string `json:"message,omitempty"`
}

const indexMagic = "MSIX"

// Encode serializes the index as a self-checking binary envelope: magic,
// schema version, input digest, byte count, body length, JSON body and a
// SHA-256 of the body. A truncated or edited index fails to load.
func (ix *Index) Encode() ([]byte, error) {
	body, err := json.Marshal(ix)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	var buf bytes.Buffer
	buf.WriteString(indexMagic)
	var v [2]byte
	binary.BigEndian.PutUint16(v[:], uint16(IndexVersion))
	buf.Write(v[:])
	buf.Write(body)
	var bodyLen [4]byte
	binary.BigEndian.PutUint32(bodyLen[:], uint32(len(body)))
	buf.Write(bodyLen[:])
	buf.Write(sum[:])
	return buf.Bytes(), nil
}

// Decode parses an index envelope and verifies its integrity and schema.
func Decode(data []byte) (*Index, error) {
	const fixed = len(indexMagic) + 2 + 4 + sha256.Size
	if len(data) < fixed {
		return nil, fmt.Errorf("%w: %d bytes is below the %d-byte minimum", ErrIndexTruncated, len(data), fixed)
	}
	if string(data[:len(indexMagic)]) != indexMagic {
		return nil, fmt.Errorf("%w: bad magic", ErrIndexVersion)
	}
	pos := len(indexMagic)
	ver := binary.BigEndian.Uint16(data[pos:])
	pos += 2
	if int(ver) != IndexVersion {
		return nil, fmt.Errorf("%w: file schema %d, this build reads %d", ErrIndexVersion, ver, IndexVersion)
	}
	trailer := len(data) - (4 + sha256.Size)
	if trailer < pos {
		return nil, ErrIndexTruncated
	}
	body := data[pos:trailer]
	declared := binary.BigEndian.Uint32(data[trailer:])
	if int(declared) != len(body) {
		return nil, fmt.Errorf("%w: body is %d bytes, trailer declares %d", ErrIndexTruncated, len(body), declared)
	}
	want := sha256.Sum256(body)
	if !bytes.Equal(want[:], data[trailer+4:]) {
		return nil, fmt.Errorf("%w: body checksum mismatch", ErrIndexTruncated)
	}
	var ix Index
	if err := json.Unmarshal(body, &ix); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIndexVersion, err)
	}
	if ix.Version != IndexVersion {
		return nil, fmt.Errorf("%w: body schema %d", ErrIndexVersion, ix.Version)
	}
	return &ix, nil
}

// Validate reports whether the index was built from exactly this input.
func (ix *Index) Validate(digest Digest, size int64) error {
	if ix.Version != IndexVersion {
		return fmt.Errorf("%w: index %d, build %d", ErrIndexVersion, ix.Version, IndexVersion)
	}
	if ix.InputBytes != size {
		return fmt.Errorf("%w: index covers %d bytes, input is %d", ErrIndexStale, ix.InputBytes, size)
	}
	if ix.Input != digest.String() {
		return fmt.Errorf("%w: digest %s, input %s", ErrIndexStale, trimHex(ix.Input), trimHex(digest.String()))
	}
	return nil
}

func trimHex(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:16] + "..."
}

// ReuseOutcome describes what happened when an existing index was offered
// to a new run.
type ReuseOutcome string

const (
	ReuseOK       ReuseOutcome = "reused"
	ReuseRebuilt  ReuseOutcome = "rebuilt"
	ReuseRejected ReuseOutcome = "rejected"
	ReuseNoIndex  ReuseOutcome = "absent"
)

// LoadOrReject decodes a stored index and checks it against the input
// digest. Any mismatch, truncation or version difference returns the
// reason and a nil index so the caller rescans.
func LoadOrReject(stored []byte, digest Digest, size int64) (*Index, ReuseOutcome, error) {
	if len(stored) == 0 {
		return nil, ReuseNoIndex, nil
	}
	ix, err := Decode(stored)
	if err != nil {
		return nil, ReuseRejected, err
	}
	if err := ix.Validate(digest, size); err != nil {
		return nil, ReuseRejected, err
	}
	return ix, ReuseOK, nil
}

// ReadAllBounded reads at most limit bytes; exceeding limit is an error.
func ReadAllBounded(r io.Reader, limit int64) ([]byte, error) {
	br := bufio.NewReaderSize(r, digestBuffer)
	var buf bytes.Buffer
	n, err := io.CopyN(&buf, br, limit+1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n > limit {
		return nil, fmt.Errorf("input exceeds the %d-byte limit", limit)
	}
	return buf.Bytes(), nil
}
