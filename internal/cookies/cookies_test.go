package cookies

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const netscape = "# Netscape HTTP Cookie File\n" +
	"#HttpOnly_.muse.ai\tTRUE\t/\tTRUE\t1893456000\thatch_sess\tSESS1\n" +
	".muse.ai\tTRUE\t/\tTRUE\t1893456000\tother\tX\n" +
	"example.com\tTRUE\t/\tFALSE\t1893456000\tnope\tY\n"

func TestLoadNetscapeKeepsOnlyMuseAI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cookies.txt")
	if err := os.WriteFile(path, []byte(netscape), 0o600); err != nil {
		t.Fatal(err)
	}
	header, err := LoadCookies(path)
	if err != nil {
		t.Fatal(err)
	}
	if header != "hatch_sess=SESS1; other=X" {
		t.Fatalf("got %q", header)
	}
	if got := CookieFileExpiry(path); got != 1893456000 {
		t.Fatalf("expiry = %d", got)
	}
}

func TestLoadNetscapeCRLF(t *testing.T) {
	// Cookies files written on Windows end lines with CRLF. A stray
	// \r in a cookie value makes Go's HTTP client reject the whole
	// Cookie header ("invalid HTTP header value"), so the reader must
	// strip it.
	path := filepath.Join(t.TempDir(), "cookies.txt")
	crlf := strings.ReplaceAll(netscape, "\n", "\r\n")
	if err := os.WriteFile(path, []byte(crlf), 0o600); err != nil {
		t.Fatal(err)
	}
	header, err := LoadCookies(path)
	if err != nil {
		t.Fatal(err)
	}
	if header != "hatch_sess=SESS1; other=X" {
		t.Fatalf("got %q", header)
	}
	if strings.Contains(header, "\r") {
		t.Fatalf("header still carries \\r: %q", header)
	}
}

func TestJarToHeaderStripsCRLF(t *testing.T) {
	jar := []Cookie{{Name: "hatch_sess", Value: "S\r"}, {Name: "x", Value: "Y\n"}}
	if got := JarToHeader(jar); got != "hatch_sess=S; x=Y" {
		t.Fatalf("got %q", got)
	}
}

func TestLoadHeaderLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cookies.txt")
	if err := os.WriteFile(path, []byte("hatch_sess=SESS1; other=X\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	header, err := LoadCookies(path)
	if err != nil {
		t.Fatal(err)
	}
	if header != "hatch_sess=SESS1; other=X" {
		t.Fatalf("got %q", header)
	}
}

func TestLoadJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cookies.txt")
	if err := os.WriteFile(path, []byte(`{"cookies": {"hatch_sess": "SESS1", "a": "b"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	header, err := LoadCookies(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(header, "hatch_sess=SESS1") {
		t.Fatalf("got %q", header)
	}
}

func TestFindCookieFilesNewestFirst(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("EVX_CONFIG_DIR", filepath.Join(home, ".config", "evx"))
	dir := filepath.Join(home, ".config", "evx")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(netscape, "1893456000", "1700000000", 1)
	newer := strings.Replace(netscape, "1893456000", "1900000000", 1)
	if err := os.WriteFile(filepath.Join(dir, "cookies-firefox.txt"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cookies-edge.txt"), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	files := FindCookieFiles()
	if len(files) != 2 {
		t.Fatalf("got %v", files)
	}
	if !strings.HasSuffix(files[0], "cookies-edge.txt") {
		t.Fatalf("newest first: %v", files)
	}
}

func TestJarHelpers(t *testing.T) {
	jar := []Cookie{
		{Name: "hatch_sess", Value: "S", Expires: 123},
		{Name: "empty", Value: ""},
	}
	if got := JarToHeader(jar); got != "hatch_sess=S" {
		t.Fatalf("got %q", got)
	}
	if got := HatchSessExpiry(jar); got != 123 {
		t.Fatalf("expiry = %d", got)
	}
	if Find(jar, "nope") != nil {
		t.Fatal("expected nil")
	}
}
