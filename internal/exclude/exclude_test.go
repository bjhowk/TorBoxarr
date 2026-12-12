package exclude

import "testing"

func TestMatch(t *testing.T) {
	m := Parse("*.exe\n*.LNK\n\n# comment\nsample\nregex:^.*\\.scr$\n[invalid")
	if m.Len() != 4 {
		t.Fatalf("expected 4 patterns, got %d", m.Len())
	}
	cases := map[string]bool{
		"Movie.2024.2160p/Movie.2024.2160p.mkv": false,
		"Movie.2024.2160p/Movie.2024.2160p.exe": true,
		"Movie.2024.2160p/setup.EXE":            true,
		"Show.S01E01/Show.S01E01.mkv.lnk":       true,
		"Movie/Sample/movie-sample.mkv":         true,
		"Movie\\codec.scr":                      true,
		"Movie/screenshots/shot.png":            false,
		"":                                      false,
	}
	for in, want := range cases {
		if got := m.Match(in); got != want {
			t.Errorf("Match(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestEmpty(t *testing.T) {
	var m *Matcher
	if !m.Empty() || m.Match("a.exe") {
		t.Fatal("nil matcher must match nothing")
	}
	if !Parse("\n  \n# only comment").Empty() {
		t.Fatal("expected empty matcher")
	}
}
