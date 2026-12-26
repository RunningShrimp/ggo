// Package contract interprets the OpenAPI subset shared by the ggo CLI and MCP.
package contract

import "strings"

// Security accepts only an explicit [] (public) or a single named scheme.
// A missing or null field decodes to a nil slice and cannot imply public access.
func Security(sec []map[string][]string) (scheme string, perms []string, ok bool) {
	if len(sec) == 0 {
		return "", nil, sec != nil
	}
	if len(sec) == 1 && len(sec[0]) == 1 {
		for name, values := range sec[0] {
			if strings.TrimSpace(name) != "" && values != nil {
				return name, values, true
			}
		}
	}
	return "", nil, false
}
