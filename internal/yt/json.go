package yt

import (
	"sort"
	"strconv"
)

// get walks a decoded JSON value by map keys and list indexes; nil where the path ends early.
func get(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[k]
		case int:
			l, ok := v.([]any)
			if !ok {
				return nil
			}
			if k < 0 {
				k += len(l)
			}
			if k < 0 || k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func str(v any, path ...any) string {
	switch s := get(v, path...).(type) {
	case string:
		return s
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	}
	return ""
}

func asList(v any) []any { l, _ := v.([]any); return l }

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }

// runsText joins a text object's runs, or gives its simpleText.
func runsText(t any) string {
	if s := str(t, "simpleText"); s != "" {
		return s
	}
	out := ""
	for _, r := range asList(get(t, "runs")) {
		out += str(r, "text")
	}
	return out
}

// walk calls fn on every object in v, depth first in document order; fn returning false skips
// that object's children.
func walk(v any, fn func(m map[string]any) bool) {
	switch x := v.(type) {
	case map[string]any:
		if !fn(x) {
			return
		}
		// Keys sorted, so a walk is the same every time; order that matters is in lists.
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			walk(x[k], fn)
		}
	case []any:
		for _, c := range x {
			walk(c, fn)
		}
	}
}
