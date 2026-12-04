package ids

import (
	"regexp"
	"testing"
	"time"
)

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-([47])[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestUUIDs(t *testing.T) {
	if m := uuidRe.FindStringSubmatch(UUIDv4()); m == nil || m[1] != "4" {
		t.Fatal("bad v4")
	}
	a := UUIDv7(time.UnixMilli(1000))
	b := UUIDv7(time.UnixMilli(2000))
	if m := uuidRe.FindStringSubmatch(a); m == nil || m[1] != "7" || a >= b {
		t.Fatalf("bad v7 ordering: %s %s", a, b)
	}
	if len(Hex(4)) != 8 {
		t.Fatal("bad hex length")
	}
}
