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

// PathToFileURI converts an absolute local Windows, UNC, or POSIX path into a
// file:// URI suitable for Antigravity trajectory_metadata_blob and
// conversation_summaries. Relative or malformed paths return "".
func PathToFileURI(localPath string) string {
	p := strings.TrimSpace(localPath)
	if p == "" {
		return ""
	}
	// Normalize Windows extended-length prefixes (\\?\UNC\... and \\?\C:\...).
	if len(p) >= 8 && strings.EqualFold(p[:8], `\\?\UNC\`) {
		p = `\\` + p[8:]
	} else if strings.HasPrefix(p, `\\?\`) {
		p = p[4:]
	}
	if strings.HasPrefix(p, `\\`) {
		rest := strings.ReplaceAll(p[2:], `\`, "/")
		host, pathPart, _ := strings.Cut(rest, "/")
		if host == "" {
			return ""
		}
		pathPart = strings.TrimRight(pathPart, "/")
		u := url.URL{Scheme: "file", Host: host, Path: "/" + pathPart}
		return u.String()
	}
	if len(p) >= 2 && isASCIIAlpha(p[0]) && p[1] == ':' {
		// Reject drive-relative paths like "C:work\calc".
		if len(p) > 2 && p[2] != '\\' && p[2] != '/' {
			return ""
		}
		slash := strings.ReplaceAll(p, `\`, "/")
		rest := strings.TrimRight(slash[2:], "/")
		if rest == "" {
			slash = slash[:2] + "/"
		} else {
			slash = slash[:2] + rest
		}
		u := url.URL{Scheme: "file", Path: "/" + slash}
		return u.String()
	}
	if strings.HasPrefix(p, "/") {
		trimmed := strings.TrimRight(p, "/")
		if trimmed == "" {
			trimmed = "/"
		}
		u := url.URL{Scheme: "file", Path: trimmed}
		return u.String()
	}
	return ""
}

// DesktopFileURI formats localPath using Antigravity Desktop / VS Code's
// canonical file URI style for Windows drive paths (lowercase drive letter
// with percent-encoded colon, e.g. file:///e%3A/Study/%E7%A7%91%E7%A0%94).
// UNC and POSIX paths match PathToFileURI.
func DesktopFileURI(localPath string) string {
	uri := PathToFileURI(localPath)
	if len(uri) >= 10 && strings.HasPrefix(uri, "file:///") && isASCIIAlpha(uri[8]) && uri[9] == ':' {
		drive := strings.ToLower(uri[8:9])
		return "file:///" + drive + "%3A" + uri[10:]
	}
	return uri
}

// RawWorkspaceURI formats localPath using lowercase Windows drive letters with
// an unencoded colon (e.g. file:///e:/Study/%E7%A7%91%E7%A0%94), matching
// Antigravity Desktop's trajectory_metadata_blob f1.f1 workspace entry.
func RawWorkspaceURI(localPath string) string {
	uri := PathToFileURI(localPath)
	if len(uri) >= 10 && strings.HasPrefix(uri, "file:///") && isASCIIAlpha(uri[8]) && uri[9] == ':' {
		drive := strings.ToLower(uri[8:9])
		return "file:///" + drive + ":" + uri[10:]
	}
	return uri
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
