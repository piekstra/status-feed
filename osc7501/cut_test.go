package osc7501

import (
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutEdges(t *testing.T) {
	for _, c := range []struct {
		s     string
		limit int
		want  string
	}{
		{"abcdef", 0, ""},
		{"abcdef", 2, ""},
		{"abcdef", 3, "…"},
		{"abcdef", 6, "abcdef"},
		{"abcdef", 5, "ab…"},
		{"éé", 4, "éé"},
		{"éé", 3, "…"},
		{"aéé", 4, "a…"},
		{"ébcd", 4, "…"},
	} {
		if got := Cut(c.s, c.limit); got != c.want {
			t.Errorf("Cut(%q, %d) = %q, want %q", c.s, c.limit, got, c.want)
		}
	}
}

func TestEncodedTextIsCutToItsLimit(t *testing.T) {
	for _, c := range []struct {
		key   string
		limit int
		build func(string) Report
	}{
		{"title", MaxTitle, func(s string) Report { return Report{State: Working, Title: s} }},
		{"msg", MaxMsg, func(s string) Report { return Report{State: Working, Msg: s} }},
	} {
		for _, text := range []string{strings.Repeat("é", c.limit), strings.Repeat("a", c.limit)} {
			seq, err := Encode(c.build(text))
			if err != nil {
				t.Fatal(err)
			}
			decoded := field(t, seq, c.key)
			switch {
			case len(text) <= c.limit && decoded != text:
				t.Errorf("%s at its limit was changed", c.key)
			case len(text) > c.limit && (len(decoded) > c.limit || !strings.HasSuffix(decoded, "…") || !utf8.ValidString(decoded)):
				t.Errorf("%s over its limit: %d bytes, ends %q", c.key, len(decoded), decoded[len(decoded)-3:])
			}
		}
	}
}

func field(t *testing.T, seq, key string) string {
	t.Helper()
	for _, p := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b]7501;"), "\x1b\\"), ":") {
		if v, ok := strings.CutPrefix(p, key+"="); ok {
			b, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatalf("no %s in %q", key, seq)
	return ""
}
