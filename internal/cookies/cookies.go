// Package cookies reads the muse.ai login from a cookies.txt file.
//
// The key cookie is hatch_sess (domain muse.ai / .muse.ai). Cookie values
// are the user's login: they are never printed or written to logs.
// Only muse.ai rows are read, nothing else.
package cookies

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ErrNoLogin is returned when no muse.ai login (hatch_sess) is found.
var ErrNoLogin = errors.New("no muse.ai login (hatch_sess)")

// Cookie is one entry of a jar.
type Cookie struct {
	Name    string
	Value   string
	Domain  string
	Path    string
	Secure  bool
	Expires int64 // epoch seconds; 0 = session cookie
}

// JarToHeader renders a jar as a `Cookie: a=b; c=d` header value.
// Values are stripped of CR/LF: a cookies file written on Windows ends
// its lines with CRLF, and a stray \r in a header value makes Go's HTTP
// client reject the whole request ("invalid HTTP header value").
func JarToHeader(jar []Cookie) string {
	parts := make([]string, 0, len(jar))
	clean := strings.NewReplacer("\r", "", "\n", "")
	for _, c := range jar {
		if c.Value != "" {
			parts = append(parts, c.Name+"="+clean.Replace(c.Value))
		}
	}
	return strings.Join(parts, "; ")
}

// Find returns the cookie with that name, or nil.
func Find(jar []Cookie, name string) *Cookie {
	for i := range jar {
		if jar[i].Name == name {
			return &jar[i]
		}
	}
	return nil
}

// HatchSessExpiry is the expiry (epoch seconds) of hatch_sess, or 0 when
// it is a session cookie with no date.
func HatchSessExpiry(jar []Cookie) int64 {
	c := Find(jar, "hatch_sess")
	if c == nil || c.Expires <= 0 {
		return 0
	}
	return c.Expires
}

// LoadCookies reads a cookies file: a `a=b; c=d` header line, a
// {"cookies": {...}} JSON object, or a Netscape jar. It returns the
// Cookie header value. Only muse.ai rows are kept from Netscape files.
func LoadCookies(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, "{") {
		var d map[string]any
		if err := json.Unmarshal([]byte(text), &d); err == nil {
			inner := d
			if c, ok := d["cookies"].(map[string]any); ok {
				inner = c
			}
			parts := make([]string, 0, len(inner))
			for k, v := range inner {
				if s, ok := v.(string); ok {
					parts = append(parts, k+"="+s)
				}
			}
			sort.Strings(parts)
			if len(parts) > 0 {
				return strings.Join(parts, "; "), nil
			}
		}
	}
	jar, err := parseNetscape(string(raw))
	if err == nil {
		if header := JarToHeader(jar); header != "" {
			return header, nil
		}
	}
	// No jar rows: a bare `a=b; c=d` header line is also accepted.
	if strings.Contains(text, "hatch_sess=") || strings.Contains(text, "datr=") {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") &&
				strings.Contains(line, "=") && strings.Contains(line, ";") {
				return line, nil
			}
		}
		return strings.Join(strings.Fields(text), " "), nil
	}
	return "", ErrNoLogin
}

// ParseNetscape parses Netscape-format jar lines (tab-separated, 7
// columns) and keeps only muse.ai rows.
func parseNetscape(text string) ([]Cookie, error) {
	var jar []Cookie
	for _, line := range strings.Split(text, "\n") {
		// Windows files end lines with CRLF; a trailing \r would
		// otherwise stick to the value (the last column).
		line = strings.TrimSuffix(line, "\r")
		line = strings.TrimPrefix(line, "#HttpOnly_")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 7 {
			continue
		}
		domain := strings.ToLower(cols[0])
		if domain != "muse.ai" && domain != ".muse.ai" {
			continue
		}
		exp, _ := strconv.ParseInt(strings.TrimSpace(cols[4]), 10, 64)
		jar = append(jar, Cookie{
			Name:    strings.TrimSpace(cols[5]),
			Value:   strings.TrimSpace(cols[6]),
			Domain:  strings.TrimSpace(cols[0]),
			Path:    strings.TrimSpace(cols[2]),
			Secure:  strings.EqualFold(strings.TrimSpace(cols[3]), "TRUE"),
			Expires: exp,
		})
	}
	if len(jar) == 0 {
		return nil, ErrNoLogin
	}
	return jar, nil
}

// CookieFileExpiry is the expiry (epoch) of hatch_sess in a cookies file,
// or 0 when the file carries no date (header and JSON formats).
func CookieFileExpiry(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimPrefix(line, "#HttpOnly_")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) >= 7 && cols[5] == "hatch_sess" {
			exp, err := strconv.ParseInt(strings.TrimSpace(cols[4]), 10, 64)
			if err != nil {
				return 0
			}
			return exp
		}
	}
	return 0
}

// FindCookieFiles returns exported cookies files, newest hatch_sess first:
// ~/.config/evx/cookies-<browser>.txt plus the legacy ~/cookies.txt.
// Files that do not parse or have no hatch_sess are skipped; unknown
// expiry sorts last.
func FindCookieFiles() []string {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config", "evx")
	if d := os.Getenv("EVX_CONFIG_DIR"); d != "" {
		dir = d
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "cookies-*.txt"))
	if legacy := filepath.Join(home, "cookies.txt"); fileExists(legacy) {
		paths = append(paths, legacy)
	}
	type scored struct {
		path   string
		expiry int64
	}
	var found []scored
	for _, p := range paths {
		header, err := LoadCookies(p)
		if err != nil || !strings.Contains(header, "hatch_sess=") {
			continue
		}
		found = append(found, scored{p, CookieFileExpiry(p)})
	}
	sort.Slice(found, func(i, j int) bool {
		// Unknown expiry (0) sorts last.
		if found[i].expiry == 0 {
			return false
		}
		if found[j].expiry == 0 {
			return true
		}
		return found[i].expiry > found[j].expiry
	})
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, f.path)
	}
	return out
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
