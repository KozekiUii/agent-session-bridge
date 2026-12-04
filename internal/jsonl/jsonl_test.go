package jsonl

import "testing"

func TestSplitHandlesBOMCRLFAndBlankLines(t *testing.T) {
	lines := Split([]byte("\xef\xbb\xbf{\"a\":1}\r\n\r\n{\"b\":2}"))
	if len(lines) != 2 || string(lines[0].Data) != `{"a":1}` || lines[1].No != 3 {
		t.Fatalf("got %+v", lines)
	}
}

func TestMarshalDoesNotEscapeHTML(t *testing.T) {
	out, err := Marshal([]any{map[string]string{"t": "<x>&"}})
	if err != nil || string(out) != "{\"t\":\"<x>&\"}\n" {
		t.Fatalf("got %q, %v", out, err)
	}
}
