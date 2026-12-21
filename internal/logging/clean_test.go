package logging

import "testing"

// TestOneLineFoldsWhitespaceAndControlCharacters: every run of whitespace
// and control characters is one space, with none at either end.
func TestOneLineFoldsWhitespaceAndControlCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"Add CSV\x00 parser":           "Add CSV parser",
		"Fix\x1b[2J the export\x07":    "Fix [2J the export",
		"  a\n\tb\r\nc  ":              "a b c",
		"Done\x1b[31m":                 "Done [31m",
		"":                             "",
		"\x00\x07 ":                    "",
		"plain text stays as it is":    "plain text stays as it is",
		"non\u00a0breaking\u0085space": "non breaking space",
	} {
		if got := OneLine(in); got != want {
			t.Errorf("OneLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestWebLinkKeepsOnlyHTTPURLsWithAHost: an http(s) URL with a host, in any
// case, trimmed; anything else, or one holding whitespace or a control
// character, is "".
func TestWebLinkKeepsOnlyHTTPURLsWithAHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://linear.app/acme/issue/ENG-1": "https://linear.app/acme/issue/ENG-1",
		"HTTPS://linear.app/acme/issue/ENG-1": "HTTPS://linear.app/acme/issue/ENG-1",
		" http://example.test/x ":             "http://example.test/x",
		"https://":                            "",
		"https:///path":                       "",
		"http://[::1":                         "",
		"https://linear.app/x\x1b[2J":         "",
		"https://x.test/a b":                  "",
		"https://x.test/a\x00b":               "",
		"javascript:alert(1)":                 "",
		"data:text/html,x":                    "",
		"ftp://x.test/f":                      "",
		"//x.test/no-scheme":                  "",
		"":                                    "",
	} {
		if got := WebLink(in); got != want {
			t.Errorf("WebLink(%q) = %q, want %q", in, got, want)
		}
	}
}
