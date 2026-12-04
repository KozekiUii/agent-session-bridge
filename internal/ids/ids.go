// Package ids generates identifiers for new target sessions.
package ids

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

func fill(b []byte) {
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
}

func format(b []byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func UUIDv4() string {
	var b [16]byte
	fill(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return format(b[:])
}

// UUIDv7 is time-ordered (Codex and Pi use v7-style IDs).
func UUIDv7(t time.Time) string {
	var b [16]byte
	fill(b[:])
	ms := uint64(t.UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (40 - 8*i))
	}
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	return format(b[:])
}

// Hex returns 2*n random lowercase hex characters.
func Hex(n int) string {
	b := make([]byte, n)
	fill(b)
	return hex.EncodeToString(b)
}
