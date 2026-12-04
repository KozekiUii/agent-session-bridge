package agy

import (
	"encoding/json"
	"net/url"
	"strings"
)

// FileURIToPath converts a file:// URI (including Windows percent-encoded
// drive letters and CJK paths) into a local path. Non-file or malformed URIs
// return "".
func FileURIToPath(uri string) string {
	uri = strings.TrimSpace(uri)
	if len(uri) < 7 || !strings.EqualFold(uri[:7], "file://") {
		return ""
	}
	u, err := url.Parse(uri)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return ""
	}
	p := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		rest := strings.ReplaceAll(p, "/", `\`)
		if len(rest) > 1 {
			rest = strings.TrimRight(rest, `\`)
		}
		return `\\` + u.Host + rest
	}
	if p == "" {
		return ""
	}
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		p = strings.ReplaceAll(p[1:], "/", `\`)
		if len(p) > 3 {
			p = strings.TrimRight(p, `\`)
		} else if len(p) == 2 {
			p += `\`
		}
		return p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// ParseWorkspaceURIs parses a JSON array of workspace URIs (from
// conversation_summaries.workspace_uris) and returns the first valid file path.
func ParseWorkspaceURIs(raw string) string {
	var uris []string
	if json.Unmarshal([]byte(raw), &uris) != nil {
		return ""
	}
	for _, u := range uris {
		if p := FileURIToPath(u); p != "" {
			return p
		}
	}
	return ""
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
