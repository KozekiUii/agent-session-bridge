// Package jsonl splits and encodes JSON Lines files.
package jsonl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type Line struct {
	No   int // 1-based physical line number
	Data []byte
}

// Split returns non-blank lines, tolerating a UTF-8 BOM and CRLF endings.
func Split(data []byte) []Line {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var out []Line
	no := 0
	for len(data) > 0 {
		no++
		var l []byte
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			l, data = data[:i], data[i+1:]
		} else {
			l, data = data, nil
		}
		l = bytes.TrimRight(l, "\r")
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		out = append(out, Line{No: no, Data: l})
	}
	return out
}

// Marshal encodes one record per line (LF endings, no HTML escaping).
func Marshal(records []any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for i, r := range records {
		if err := enc.Encode(r); err != nil {
			return nil, fmt.Errorf("encode record %d: %w", i, err)
		}
	}
	return buf.Bytes(), nil
}

// ObjectArgs returns args as a JSON object, wrapping non-object values as {"input": ...}.
func ObjectArgs(args string) json.RawMessage {
	t := strings.TrimSpace(args)
	if strings.HasPrefix(t, "{") && json.Valid([]byte(t)) {
		return json.RawMessage(t)
	}
	b, _ := json.Marshal(map[string]string{"input": args})
	return b
}
