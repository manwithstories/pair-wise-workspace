package archive

import "encoding/binary"

func putUint64(b []byte, v uint64) { binary.BigEndian.PutUint64(b, v) }

func beUint64(b []byte) uint64 { return binary.BigEndian.Uint64(b[:8]) }
