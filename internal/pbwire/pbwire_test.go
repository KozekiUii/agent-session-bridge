package pbwire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
)

func TestRoundTrip(t *testing.T) {
	ts := time.Date(2026, 12, 4, 3, 30, 15, 123456789, time.UTC)
	var sub []byte
	sub = AppendString(sub, 1, "inner")
	sub = AppendVarint(sub, 2, 42)

	var msg []byte
	msg = AppendVarint(msg, 1, 15)
	msg = AppendString(msg, 2, "hello 世界")
	msg = AppendBytes(msg, 3, []byte{0xde, 0xad, 0xbe, 0xef})
	msg = AppendMessage(msg, 4, sub)
	msg = AppendTimestamp(msg, 5, ts)
	msg = AppendString(msg, 6, "first")
	msg = AppendString(msg, 6, "second")
	msg = AppendTimestamp(msg, 7, time.Time{}) // zero time omitted

	fields, err := Decode(msg)
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}
	if v, ok := FirstVarint(fields, 1); !ok || v != 15 {
		t.Fatalf("f1 = %d, %v", v, ok)
	}
	if s, ok := FirstString(fields, 2); !ok || s != "hello 世界" {
		t.Fatalf("f2 = %q, %v", s, ok)
	}
	if b, ok := FirstBytes(fields, 3); !ok || !bytes.Equal(b, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Fatalf("f3 = %x, %v", b, ok)
	}
	subRaw, ok := FirstBytes(fields, 4)
	if !ok {
		t.Fatal("missing f4")
	}
	subFields, err := Decode(subRaw)
	if err != nil {
		t.Fatalf("Decode sub: %v", err)
	}
	if s, ok := FirstString(subFields, 1); !ok || s != "inner" {
		t.Fatalf("sub.f1 = %q, %v", s, ok)
	}
	if v, ok := FirstVarint(subFields, 2); !ok || v != 42 {
		t.Fatalf("sub.f2 = %d, %v", v, ok)
	}
	tsRaw, ok := FirstBytes(fields, 5)
	if !ok {
		t.Fatal("missing f5")
	}
	gotTS, err := DecodeTimestamp(tsRaw)
	if err != nil || !gotTS.Equal(ts) {
		t.Fatalf("ts = %v (%v), want %v", gotTS, err, ts)
	}
	all6 := AllBytes(fields, 6)
	if len(all6) != 2 || string(all6[0]) != "first" || string(all6[1]) != "second" {
		t.Fatalf("f6 = %q", all6)
	}
	if _, ok := FirstBytes(fields, 7); ok {
		t.Fatal("zero timestamp should be omitted")
	}
}

func TestSkipsFixed32AndFixed64(t *testing.T) {
	var msg []byte
	msg = binary.AppendUvarint(msg, (1<<3)|uint64(WireFixed64))
	msg = append(msg, 1, 2, 3, 4, 5, 6, 7, 8)
	msg = binary.AppendUvarint(msg, (2<<3)|uint64(WireFixed32))
	msg = append(msg, 9, 10, 11, 12)
	msg = AppendString(msg, 3, "after")

	fields, err := Decode(msg)
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}
	if len(fields) != 3 {
		t.Fatalf("len = %d, want 3", len(fields))
	}
	if fields[0].Type != WireFixed64 || len(fields[0].Bytes) != 8 {
		t.Fatalf("f0 = %+v", fields[0])
	}
	if fields[1].Type != WireFixed32 || len(fields[1].Bytes) != 4 {
		t.Fatalf("f1 = %+v", fields[1])
	}
	if s, ok := FirstString(fields, 3); !ok || s != "after" {
		t.Fatalf("f3 = %q, %v", s, ok)
	}
}

func TestDecodeRejectsInvalidWire(t *testing.T) {
	cases := []struct {
		name string
		buf  []byte
	}{
		{"field number zero", []byte{0x00, 0x01}},
		{"group start wire type 3", []byte{(1 << 3) | 3}},
		{"group end wire type 4", []byte{(1 << 3) | 4}},
		{"unknown wire type 6", []byte{(1 << 3) | 6}},
		{"unknown wire type 7", []byte{(1 << 3) | 7}},
		{"truncated tag", []byte{0x80}},
		{"truncated varint", []byte{(1 << 3) | 0, 0x80}},
		{"overflow varint", []byte{(1 << 3) | 0, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x02}},
		{"truncated bytes", []byte{(1 << 3) | 2, 0x05, 'a', 'b'}},
		{"truncated fixed64", []byte{(1 << 3) | 1, 1, 2, 3}},
		{"truncated fixed32", []byte{(1 << 3) | 5, 1, 2}},
		{"field number above max", binary.AppendUvarint(nil, ((1<<29)<<3)|0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Decode(c.buf)
			if !errors.Is(err, errs.ErrUnsupported) {
				t.Fatalf("got err = %v, want ErrUnsupported", err)
			}
		})
	}
}

func TestDecodeRejectsTooManyFields(t *testing.T) {
	buf := make([]byte, 0, (MaxFields+1)*2)
	for i := 0; i < MaxFields+1; i++ {
		buf = append(buf, (1<<3)|0, 0x01)
	}
	_, err := Decode(buf)
	if !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("got err = %v, want ErrUnsupported", err)
	}
}

func TestDecodeTimestampValidation(t *testing.T) {
	if ts, err := DecodeTimestamp(nil); err != nil || !ts.IsZero() {
		t.Fatalf("empty ts = %v, %v", ts, err)
	}
	bad := AppendVarint(AppendVarint(nil, 1, 1700000000), 2, 1_000_000_000)
	if _, err := DecodeTimestamp(bad); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("bad nanos err = %v, want ErrUnsupported", err)
	}
	tooLarge := AppendVarint(nil, 1, 300000000000)
	if _, err := DecodeTimestamp(tooLarge); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("tooLarge sec err = %v, want ErrUnsupported", err)
	}
	negSec := int64(-70000000000)
	tooSmall := AppendVarint(nil, 1, uint64(negSec))
	if _, err := DecodeTimestamp(tooSmall); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("tooSmall sec err = %v, want ErrUnsupported", err)
	}
}
