// Package sections loads configs/section_map.yaml (design 5.1): Guardian sectionId to Newsroom class,
// the simulator's answer key. Python reads the same file to label the cold-start corpus
// (news.sections); both apply the same consistency checks.
package sections

import (
	"fmt"
	"os"
	"slices"

	"go.yaml.in/yaml/v3"
)

// Map is the lookup table sectionId -> class, with the classes in file order.
type Map struct {
	Version  int
	Classes  []string
	mapping  map[string]string
	excluded map[string]bool
}

// file is the YAML layout of configs/section_map.yaml.
type file struct {
	Version int               `yaml:"version"`
	Classes []string          `yaml:"classes"`
	Map     map[string]string `yaml:"map"`
	Exclude []string          `yaml:"exclude"`
}

// Load reads and checks the YAML file at path.
func Load(path string) (Map, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Map{}, err
	}
	m, err := Parse(data)
	if err != nil {
		return Map{}, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// Parse builds the map from YAML bytes. It fails when classes repeat, a section maps to an unknown
// class, a section is both mapped and excluded, or a class has no section.
func Parse(data []byte) (Map, error) {
	var f file
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Map{}, err
	}
	known := map[string]bool{}
	for _, c := range f.Classes {
		if known[c] {
			return Map{}, fmt.Errorf("class %q appears twice", c)
		}
		known[c] = true
	}
	used := map[string]bool{}
	for section, class := range f.Map {
		if !known[class] {
			return Map{}, fmt.Errorf("section %q maps to class %q, which does not exist", section, class)
		}
		used[class] = true
	}
	excluded := map[string]bool{}
	for _, section := range f.Exclude {
		if _, mapped := f.Map[section]; mapped {
			return Map{}, fmt.Errorf("section %q is both mapped and excluded", section)
		}
		excluded[section] = true
	}
	for _, c := range f.Classes {
		if !used[c] {
			return Map{}, fmt.Errorf("class %q has no Guardian section", c)
		}
	}
	return Map{Version: f.Version, Classes: slices.Clone(f.Classes), mapping: f.Map, excluded: excluded}, nil
}

// Label returns the class of a Guardian section and true, or "" and false when the section is
// excluded or unknown to the map.
func (m Map) Label(sectionID string) (string, bool) {
	class, ok := m.mapping[sectionID]
	return class, ok
}
