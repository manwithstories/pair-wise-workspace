package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/draw"
	_ "image/jpeg" // register decoders
	_ "image/png"
	"io"
	"os"
)

// DecodeError wraps a codec failure into the truncated_image fault, which is
// the deterministic outcome for short or malformed input.
func DecodeError(source string, frame int, err error) *Fault {
	return NewFault(FaultTruncatedImage, StageMedia, "decode failed").
		WithFrame(frame).WithSource(source).WithRecoverable(true).WithError(err)
}

// DecodeLimited reads at most limit bytes from r, decodes the image and
// verifies its dimensions. Exceeding limit is reported as truncated_image.
func DecodeLimited(r io.Reader, limit int64, source string, frame int) (image.Image, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, NewFault(FaultUnrecoverableIO, StageMedia, "read source").
			WithSource(source).WithFrame(frame).WithError(err)
	}
	if int64(len(data)) > limit {
		return nil, NewFault(FaultFrameTooLarge, StageMedia,
			"encoded source exceeds %d bytes", limit).WithSource(source).WithFrame(frame)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, DecodeError(source, frame, err)
	}
	b := img.Bounds()
	if err := CheckDimensions(b.Dx(), b.Dy()); err != nil {
		return nil, err.WithSource(source).WithFrame(frame)
	}
	return img, nil
}

// DecodeFile opens path relative to root and decodes it within limit bytes.
func DecodeFile(root, rel string, limit int64, frame int) (image.Image, error) {
	if err := SafeRelativePath(rel); err != nil {
		return nil, err
	}
	f, err := os.Open(joinRoot(root, rel))
	if err != nil {
		return nil, NewFault(FaultUnrecoverableIO, StageMedia, "open source").
			WithSource(rel).WithFrame(frame).WithError(err)
	}
	defer f.Close()
	return DecodeLimited(f, limit, rel, frame)
}

// SHA256Bytes returns lowercase hex SHA-256 of b.
func SHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// WritePNG streams img as PNG to w.
func WritePNG(w io.Writer, img image.Image) error {
	if err := writePNG(w, img); err != nil {
		return NewFault(FaultUnrecoverableIO, StageMedia, "encode png").WithError(err)
	}
	return nil
}

// EncodePNG writes img as PNG and returns the bytes and their SHA-256.
func EncodePNG(img image.Image) ([]byte, string, error) {
	var buf bytes.Buffer
	if err := writePNG(&buf, img); err != nil {
		return nil, "", NewFault(FaultUnrecoverableIO, StageMedia, "encode png").WithError(err)
	}
	return buf.Bytes(), SHA256Bytes(buf.Bytes()), nil
}

// RGBA converts any image to a fresh *image.RGBA in its own bounds.
func RGBA(img image.Image) *image.RGBA {
	if src, ok := img.(*image.RGBA); ok {
		return src
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}
