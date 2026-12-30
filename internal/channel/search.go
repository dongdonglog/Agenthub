package channel

import "strings"

// SearchType is assigned by a trusted dispatcher, not inferred from a stored conversation.
const SearchType = "web_search"

func SearchQuery(text string) (string, bool) {
	text = strings.TrimSpace(text)
	for _, prefix := range []string{"/search", "联网搜索"} {
		tail, ok := strings.CutPrefix(text, prefix)
		if !ok {
			continue
		}
		if tail == "" {
			return "", true
		}
		if strings.HasPrefix(tail, " ") || strings.HasPrefix(tail, "\t") || strings.HasPrefix(tail, "　") {
			return strings.TrimSpace(tail), true
		}
		if prefix == "联网搜索" {
			for _, sep := range []string{"：", ":"} {
				if q, ok := strings.CutPrefix(tail, sep); ok {
					return strings.TrimSpace(q), true
				}
			}
		}
	}
	return "", false
}
