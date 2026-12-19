package yt

import (
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
)

// ErrNoCookie is pasted text with no YouTube sign-in cookie in it.
var ErrNoCookie = errors.New("that has no YouTube sign-in cookie (SAPISID) in it")

var (
	curlHeader = regexp.MustCompile(`(?is)(?:-H|--header)\s+(?:\$?'|")cookie:\s*([^'"]+)['"]`)
	curlB      = regexp.MustCompile(`(?is)(?:-b|--cookie)\s+(?:\$?'|")([^'"]+)['"]`)
)

// NormalizeCookie takes what a person pasted and gives the Cookie header in it: a bare header
// value, "Cookie: …", a copied request's headers, a "Copy as cURL" command, a Netscape
// cookies.txt or a cookie extension's JSON export.
func NormalizeCookie(in string) (string, error) {
	in = strings.TrimSpace(strings.TrimPrefix(in, "\ufeff"))
	var cookie string
	switch {
	case strings.HasPrefix(in, "[") || strings.HasPrefix(in, "{"):
		cookie = fromJSON(in)
	case strings.Contains(in, "\t") && (strings.Contains(in, ".youtube.com") || strings.Contains(in, "# Netscape")):
		cookie = fromNetscape(in)
	case strings.HasPrefix(strings.ToLower(in), "curl "):
		if m := curlHeader.FindStringSubmatch(in); m != nil {
			cookie = m[1]
		} else if m := curlB.FindStringSubmatch(in); m != nil {
			cookie = m[1]
		}
	default:
		cookie = in
		for _, line := range strings.Split(in, "\n") { // a block of request headers
			line = strings.TrimSpace(line)
			if len(line) > 7 && strings.EqualFold(line[:7], "cookie:") {
				cookie = line[7:]
				break
			}
		}
	}
	cookie = clean(cookie)
	if len(sidCookies(cookie)) == 0 {
		return "", ErrNoCookie
	}
	return cookie, nil
}

// clean is a cookie header on one line with each name once (the last value wins).
func clean(c string) string {
	c = strings.NewReplacer("\r", "", "\n", "", "\t", " ").Replace(c)
	c = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c), "Cookie:"))
	var order []string
	vals := map[string]string{}
	for _, part := range strings.Split(c, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.ContainsAny(k, " ,") {
			continue
		}
		if _, dup := vals[k]; !dup {
			order = append(order, k)
		}
		vals[k] = strings.TrimSpace(v)
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+vals[k])
	}
	return strings.Join(out, "; ")
}

func youtubeDomain(d string) bool {
	d = strings.TrimPrefix(strings.ToLower(d), ".")
	return d == "youtube.com" || strings.HasSuffix(d, ".youtube.com")
}

func fromNetscape(in string) string {
	vals := map[string]string{}
	for _, line := range strings.Split(in, "\n") {
		line = strings.TrimRight(line, "\r")
		line = strings.TrimPrefix(line, "#HttpOnly_")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) >= 7 && youtubeDomain(f[0]) {
			vals[f[5]] = f[6]
		}
	}
	return join(vals)
}

func fromJSON(in string) string {
	var list []struct {
		Name, Value, Domain string
	}
	if json.Unmarshal([]byte(in), &list) != nil {
		var wrap struct {
			Cookies []struct{ Name, Value, Domain string } `json:"cookies"`
		}
		if json.Unmarshal([]byte(in), &wrap) != nil {
			return ""
		}
		for _, c := range wrap.Cookies {
			list = append(list, struct{ Name, Value, Domain string }{c.Name, c.Value, c.Domain})
		}
	}
	vals := map[string]string{}
	for _, c := range list {
		if c.Domain == "" || youtubeDomain(c.Domain) {
			vals[c.Name] = c.Value
		}
	}
	return join(vals)
}

func join(vals map[string]string) string {
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+vals[k])
	}
	return strings.Join(parts, "; ")
}
