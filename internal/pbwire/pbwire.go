// Package pbwire implements a bounded, zero-dependency protobuf wire-format
// encoder and decoder for Antigravity step payloads and trajectory metadata.
package pbwire

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
)

const (
	MaxFields       = 100000
	MaxMessageBytes = 64 << 20
	maxFieldNumber  = (1 << 29) - 1
	minTimestampSec = -62135596800 // 0001-01-01T00:00:00Z
	maxTimestampSec = 253402300799 // 9999-12-31T23:59:59Z
)

type WireType uint8

const (
	WireVarint  WireType = 0
	WireFixed64 WireType = 1
	WireBytes   WireType = 2
	WireFixed32 WireType = 5
)

type Field struct {
	Num    uint32
	Type   WireType
	Varint uint64
	Bytes  []byte
}

// Decode parses a single protobuf message without recursion, rejecting
// deprecated group wire types, unknown wire types, field 0, and oversized inputs.
func Decode(buf []byte) ([]Field, error) {
	if len(buf) > MaxMessageBytes {
		return nil, fmt.Errorf("%w: protobuf message exceeds %d bytes (%d)", errs.ErrUnsupported, MaxMessageBytes, len(buf))
	}
	var out []Field
	pos := 0
	for pos < len(buf) {
		if len(out) >= MaxFields {
			return nil, fmt.Errorf("%w: protobuf message exceeds %d fields", errs.ErrUnsupported, MaxFields)
		}
		tag, n := binary.Uvarint(buf[pos:])
		if n <= 0 {
			return nil, fmt.Errorf("%w: invalid protobuf tag varint at offset %d", errs.ErrUnsupported, pos)
		}
		pos += n
		fieldNum := tag >> 3
		wt := WireType(tag & 7)
		if fieldNum == 0 || fieldNum > maxFieldNumber {
			return nil, fmt.Errorf("%w: invalid protobuf field number %d", errs.ErrUnsupported, fieldNum)
		}
		switch wt {
		case WireVarint:
			v, vn := binary.Uvarint(buf[pos:])
			if vn <= 0 {
				return nil, fmt.Errorf("%w: invalid protobuf varint for field %d at offset %d", errs.ErrUnsupported, fieldNum, pos)
			}
			pos += vn
			out = append(out, Field{Num: uint32(fieldNum), Type: wt, Varint: v})
		case WireFixed64:
			if len(buf)-pos < 8 {
				return nil, fmt.Errorf("%w: truncated fixed64 for field %d", errs.ErrUnsupported, fieldNum)
			}
			out = append(out, Field{Num: uint32(fieldNum), Type: wt, Bytes: buf[pos : pos+8]})
			pos += 8
		case WireBytes:
			l, ln := binary.Uvarint(buf[pos:])
			if ln <= 0 {
				return nil, fmt.Errorf("%w: invalid length varint for field %d at offset %d", errs.ErrUnsupported, fieldNum, pos)
			}
			pos += ln
			if l > uint64(len(buf)-pos) {
				return nil, fmt.Errorf("%w: truncated length-delimited field %d (want %d, have %d)", errs.ErrUnsupported, fieldNum, l, len(buf)-pos)
			}
			end := pos + int(l)
			out = append(out, Field{Num: uint32(fieldNum), Type: wt, Bytes: buf[pos:end]})
			pos = end
		case WireFixed32:
			if len(buf)-pos < 4 {
				return nil, fmt.Errorf("%w: truncated fixed32 for field %d", errs.ErrUnsupported, fieldNum)
			}
			out = append(out, Field{Num: uint32(fieldNum), Type: wt, Bytes: buf[pos : pos+4]})
			pos += 4
		default:
			return nil, fmt.Errorf("%w: unsupported protobuf wire type %d on field %d", errs.ErrUnsupported, wt, fieldNum)
		}
	}
	return out, nil
}

// DecodeTimestamp parses a google.protobuf.Timestamp message (f1=seconds, f2=nanos).
func DecodeTimestamp(buf []byte) (time.Time, error) {
	if len(buf) == 0 {
		return time.Time{}, nil
	}
	fields, err := Decode(buf)
	if err != nil {
		return time.Time{}, err
	}
	var sec int64
	var nanos int64
	hasAny := false
	for _, f := range fields {
		switch f.Num {
		case 1:
			if f.Type != WireVarint {
				return time.Time{}, fmt.Errorf("%w: timestamp seconds has wire type %d", errs.ErrUnsupported, f.Type)
			}
			sec = int64(f.Varint)
			if sec < minTimestampSec || sec > maxTimestampSec {
				return time.Time{}, fmt.Errorf("%w: timestamp seconds out of range: %d", errs.ErrUnsupported, sec)
			}
			hasAny = true
		case 2:
			if f.Type != WireVarint {
				return time.Time{}, fmt.Errorf("%w: timestamp nanos has wire type %d", errs.ErrUnsupported, f.Type)
			}
			if f.Varint >= 1_000_000_000 {
				return time.Time{}, fmt.Errorf("%w: timestamp nanos out of range: %d", errs.ErrUnsupported, f.Varint)
			}
			nanos = int64(f.Varint)
			hasAny = true
		}
	}
	if !hasAny {
		return time.Time{}, nil
	}
	return time.Unix(sec, nanos).UTC(), nil
}

func appendTag(dst []byte, num uint32, wt WireType) []byte {
	return binary.AppendUvarint(dst, (uint64(num)<<3)|uint64(wt))
}

func AppendVarint(dst []byte, num uint32, v uint64) []byte {
	dst = appendTag(dst, num, WireVarint)
	return binary.AppendUvarint(dst, v)
}

func AppendBytes(dst []byte, num uint32, b []byte) []byte {
	dst = appendTag(dst, num, WireBytes)
	dst = binary.AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func AppendString(dst []byte, num uint32, s string) []byte {
	dst = appendTag(dst, num, WireBytes)
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func AppendMessage(dst []byte, num uint32, msg []byte) []byte {
	return AppendBytes(dst, num, msg)
}

// AppendTimestamp appends a google.protobuf.Timestamp submessage at field num.
// Zero times are omitted.
func AppendTimestamp(dst []byte, num uint32, t time.Time) []byte {
	if t.IsZero() {
		return dst
	}
	t = t.UTC()
	var sub []byte
	if sec := t.Unix(); sec != 0 {
		sub = AppendVarint(sub, 1, uint64(sec))
	}
	if ns := t.Nanosecond(); ns != 0 {
		sub = AppendVarint(sub, 2, uint64(ns))
	}
	return AppendBytes(dst, num, sub)
}

func FirstVarint(fields []Field, num uint32) (uint64, bool) {
	for _, f := range fields {
		if f.Num == num && f.Type == WireVarint {
			return f.Varint, true
		}
	}
	return 0, false
}

func FirstBytes(fields []Field, num uint32) ([]byte, bool) {
	for _, f := range fields {
		if f.Num == num && f.Type == WireBytes {
			return f.Bytes, true
		}
	}
	return nil, false
}

func FirstString(fields []Field, num uint32) (string, bool) {
	b, ok := FirstBytes(fields, num)
	if !ok {
		return "", false
	}
	return string(b), true
}

func AllBytes(fields []Field, num uint32) [][]byte {
	var out [][]byte
	for _, f := range fields {
		if f.Num == num && f.Type == WireBytes {
			out = append(out, f.Bytes)
		}
	}
	return out
}
