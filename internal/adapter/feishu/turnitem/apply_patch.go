package turnitem

import "strings"

// ApplyPatchChange describes one file operation parsed from an apply_patch
// payload (`*** Add File:`, `*** Update File:`, `*** Delete File:`, `*** Move to:`).
type ApplyPatchChange struct {
	Kind     string
	Path     string
	MovePath string
	Diff     string
}

// ParseApplyPatchChanges extracts file-level operations and their hunk bodies
// from an apply_patch input string.
func ParseApplyPatchChanges(patchText string) []ApplyPatchChange {
	patchText = strings.ReplaceAll(patchText, "\r\n", "\n")
	if strings.TrimSpace(patchText) == "" {
		return nil
	}
	lines := strings.Split(patchText, "\n")
	var changes []ApplyPatchChange
	var current *ApplyPatchChange
	var diffLines []string

	flush := func() {
		if current == nil {
			return
		}
		current.Diff = strings.TrimSpace(strings.Join(diffLines, "\n"))
		changes = append(changes, *current)
		current = nil
		diffLines = nil
	}

	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "*** Begin Patch"):
			continue
		case strings.HasPrefix(line, "*** End Patch"):
			flush()
			return changes
		case strings.HasPrefix(line, "*** Add File:"):
			flush()
			if path := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:")); path != "" {
				current = &ApplyPatchChange{Kind: "add", Path: path}
			}
		case strings.HasPrefix(line, "*** Update File:"):
			flush()
			if path := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:")); path != "" {
				current = &ApplyPatchChange{Kind: "update", Path: path}
			}
		case strings.HasPrefix(line, "*** Delete File:"):
			flush()
			if path := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:")); path != "" {
				current = &ApplyPatchChange{Kind: "delete", Path: path}
			}
		case strings.HasPrefix(line, "*** Move to:"):
			if current != nil {
				if movePath := strings.TrimSpace(strings.TrimPrefix(line, "*** Move to:")); movePath != "" {
					current.MovePath = movePath
				}
			}
		default:
			if current != nil {
				diffLines = append(diffLines, line)
			}
		}
	}
	flush()
	return changes
}

// ApplyPatchChangeMaps converts parsed apply_patch changes into the canonical
// `changes` slice shape consumed by file_change summaries and quiet working cards.
func ApplyPatchChangeMaps(changes []ApplyPatchChange) []any {
	if len(changes) == 0 {
		return nil
	}
	out := make([]any, 0, len(changes))
	for _, change := range changes {
		if strings.TrimSpace(change.Path) == "" {
			continue
		}
		entry := map[string]any{
			"path": change.Path,
			"kind": change.Kind,
		}
		if change.Diff != "" {
			entry["diff"] = change.Diff
		}
		if change.MovePath != "" {
			entry["move_path"] = change.MovePath
		}
		out = append(out, entry)
	}
	return out
}
