package newsroom

import (
	"regexp"
	"testing"
)

// TestNineUniqueSections checks the 9 topical classes of design 5.1, with no catch-all "other".
func TestNineUniqueSections(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Sections {
		if seen[s.ID] || s.ID == "other" {
			t.Fatalf("section %q repeated or catch-all", s.ID)
		}
		seen[s.ID] = true
	}
	if len(Sections) != 9 || !KnownSection("science-tech") || KnownSection("world") {
		t.Fatalf("sections %v", Sections)
	}
}

// TestIDPatterns checks Guardian ids, old ids with dots and capitals, and the fixed user ids.
func TestIDPatterns(t *testing.T) {
	users := regexp.MustCompile(IDPattern)
	for _, id := range []string{"admin", "staff", "profile/donna-lu"} {
		if !users.MatchString(id) {
			t.Errorf("user id %q rejected", id)
		}
	}
	for _, id := range []string{"science/2026/nov/20/brick-wall", "media/2007/feb/15/broadcasting.ITV1", "newsroom/2026/nov/28/demo-1a2b"} {
		if !ValidArticleID(id) {
			t.Errorf("article id %q rejected", id)
		}
	}
	for _, id := range []string{"admin", "", "/science/x", "science//x", "science/x/", "sci ence/x", "../etc"} {
		if ValidArticleID(id) {
			t.Errorf("article id %q accepted", id)
		}
	}
}
