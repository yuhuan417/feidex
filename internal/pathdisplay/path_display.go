package pathdisplay

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

var lineSuffixRe = regexp.MustCompile(`^(.*?)(?::\d+(?::\d+)?(?:-\d+(?::\d+)?)?)?$`)
var lineAnchorSuffixRe = regexp.MustCompile(`^(.*?)(?:#L(\d+)(?:C(\d+))?(?:-L?(\d+)(?:C(\d+))?)?)$`)
var lineAnchorFragmentRe = regexp.MustCompile(`^#L\d+(?:C\d+)?(?:-L?\d+(?:C\d+)?)?$`)

// IsLineAnchorFragment reports whether fragment is a line or line-range anchor
// such as #L12, #L12C3, #L20-L152, or #L20C1-L152C8.
func IsLineAnchorFragment(fragment string) bool {
	return lineAnchorFragmentRe.MatchString(strings.TrimSpace(fragment))
}

// StripFileURI extracts the local filesystem path and optional URL fragment
// from a local file:// URI (e.g. file:///path/to/file.go#L20-L152 or
// file://localhost/path/to/file.go). Returns ok=false for non-file URIs or
// remote hosts.
func StripFileURI(raw string) (localPath, fragment string, ok bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < len("file:") || !strings.EqualFold(raw[:len("file:")], "file:") {
		return "", "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "file") {
		return "", "", false
	}
	host := strings.TrimSpace(parsed.Host)
	if host != "" && !strings.EqualFold(host, "localhost") {
		return "", "", false
	}
	localPath = parsed.Path
	if localPath == "" {
		return "", "", false
	}
	// Strip leading slash on Windows drive paths like /C:/Users/...
	if len(localPath) >= 3 && localPath[0] == '/' && isASCIIAlpha(localPath[1]) && localPath[2] == ':' {
		localPath = localPath[1:]
	}
	return localPath, parsed.Fragment, true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// RenderWorkspaceDisplayPath rewrites absolute in-workspace paths (including
// local file:// URIs) to workspace-relative display paths while preserving
// optional :line[:col][-line[:col]] suffixes.
func RenderWorkspaceDisplayPath(path, workspaceCwd string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if filePath, fragment, ok := StripFileURI(path); ok {
		path = filePath
		if fragment != "" && IsLineAnchorFragment("#"+fragment) {
			path += "#" + fragment
		}
	}
	base, suffix := splitPathLineReference(path)
	base = strings.TrimSpace(base)
	if base == "" {
		return path
	}
	if !filepath.IsAbs(base) {
		return filepath.Clean(base) + suffix
	}
	workspaceCwd = strings.TrimSpace(workspaceCwd)
	if workspaceCwd != "" && pathWithinWorkspace(base, workspaceCwd) {
		if rel, err := filepath.Rel(workspaceCwd, base); err == nil && strings.TrimSpace(rel) != "" {
			return filepath.Clean(rel) + suffix
		}
	}
	return filepath.Clean(base) + suffix
}

func splitPathLineReference(path string) (base, suffix string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", ""
	}
	if matched := lineAnchorSuffixRe.FindStringSubmatch(path); len(matched) == 6 {
		base = strings.TrimSpace(matched[1])
		suffix = ":" + matched[2]
		if strings.TrimSpace(matched[3]) != "" {
			suffix += ":" + matched[3]
		}
		if strings.TrimSpace(matched[4]) != "" {
			suffix += "-" + matched[4]
			if strings.TrimSpace(matched[5]) != "" {
				suffix += ":" + matched[5]
			}
		}
		return base, suffix
	}
	base = trimLineReferenceSuffix(path)
	return base, strings.TrimPrefix(path, base)
}

func trimLineReferenceSuffix(path string) string {
	match := lineSuffixRe.FindStringSubmatch(path)
	if len(match) == 2 {
		return match[1]
	}
	return path
}

func pathWithinWorkspace(path, workspaceCwd string) bool {
	workspaceCwd = filepath.Clean(workspaceCwd)
	path = filepath.Clean(path)
	rel, err := filepath.Rel(workspaceCwd, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
