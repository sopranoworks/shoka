// Package configdoc is the deliberately-bad fixture for the config-documentation rule.
// The go tool ignores testdata, so it never reaches a build; the scanner is pointed at
// this directory by name. Four keys: one named in the fixture's example file, one named
// nowhere, one named nowhere that the fixture's own opt-out excuses, and a top-level leaf
// so the walk is exercised at both depths.
package configdoc

type WidgetConfig struct {
	InTheExample  string `yaml:"in_the_example"`
	Undocumented  int    `yaml:"undocumented_key"`
	DeprecatedKey string `yaml:"deprecated_key"`
}

type Config struct {
	Widget WidgetConfig `yaml:"widget"`
	Plain  string       `yaml:"plain"`
}
