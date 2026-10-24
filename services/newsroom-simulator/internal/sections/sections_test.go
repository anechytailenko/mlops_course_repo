package sections

import (
	"strings"
	"testing"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
)

// TestCommittedMapHasNineClasses loads configs/section_map.yaml: the nine classes of the sections
// table, football mapped to sport, and the excluded regional desk news without a label.
func TestCommittedMapHasNineClasses(t *testing.T) {
	m, err := Load(corpustest.SectionMap())
	if err != nil {
		t.Fatal(err)
	}
	want := "sport,arts,screen,lifestyle,business,politics,society,environment,science-tech"
	if got := strings.Join(m.Classes, ","); got != want {
		t.Fatalf("classes = %s, want %s", got, want)
	}
	if class, ok := m.Label("football"); !ok || class != "sport" {
		t.Fatalf("football -> %q %v", class, ok)
	}
	for _, section := range []string{"news", "not-a-section"} {
		if _, ok := m.Label(section); ok {
			t.Fatalf("%s has a label", section)
		}
	}
}

// TestParseRejectsInconsistentMaps checks each consistency rule with a small broken file.
func TestParseRejectsInconsistentMaps(t *testing.T) {
	cases := map[string]string{
		"twice":          "classes: [a, a]\nmap: {x: a}\n",
		"does not exist": "classes: [a]\nmap: {x: b}\n",
		"both mapped":    "classes: [a]\nmap: {x: a}\nexclude: [x]\n",
		"no Guardian":    "classes: [a, b]\nmap: {x: a}\n",
	}
	for want, yaml := range cases {
		if _, err := Parse([]byte(yaml)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want it to mention %q", yaml, err, want)
		}
	}
}
