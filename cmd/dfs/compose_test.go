package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The README and the sample for Docker Compose have the same settings, with the same defaults.
func TestComposeFileHasAllSettings(t *testing.T) {
	find := func(file, pattern string) map[string]string {
		found := map[string]string{}
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(must(os.ReadFile(filepath.Join("..", "..", file)))), -1) {
			if _, isTwice := found[m[1]]; isTwice {
				t.Errorf("%s has %s twice", file, m[1])
			}
			found[m[1]] = m[2]
		}
		return found
	}
	readme := find("README.md", "(?m)^\\| `(DFS_\\w+)` \\| `?([^`|]*?)`? \\|")
	compose := find("docs/compose.yaml", `(?m)^ +(?:# )?(DFS_\w+): "?([^"\n]*)"?$`)
	for name, value := range readme {
		switch value {
		case "none", "empty":
			readme[name] = ""
		case "required":
			readme[name] = "https://files.example.com"
		}
	}
	if len(readme) < 20 || !maps.Equal(readme, compose) {
		t.Errorf("README.md has\n%v\ndocs/compose.yaml has\n%v", readme, compose)
	}
}
