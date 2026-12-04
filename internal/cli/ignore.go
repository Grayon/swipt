package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

func isAlwaysExcludedName(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "dist"
}

func projectRelativePath(root string, target string) string {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == "" || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return ""
	}
	return filepath.ToSlash(rel)
}

type projectIgnorer struct {
	patterns []gitignore.Pattern
}

func newProjectIgnorer(root string) *projectIgnorer {
	ig := &projectIgnorer{}
	var walk func(string)
	walk = func(dir string) {
		rel := projectRelativePath(root, dir)
		if rel != "" && ig.ignored(rel, true) {
			return
		}
		var domain []string
		if rel != "" {
			domain = strings.Split(rel, "/")
		}
		content, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
		for line := range strings.SplitSeq(string(content), "\n") {
			line = strings.TrimRight(line, " \t\r")
			if line != "" && !strings.HasPrefix(line, "#") {
				ig.patterns = append(ig.patterns, gitignore.ParsePattern(line, domain))
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.IsDir() {
				walk(filepath.Join(dir, entry.Name()))
			}
		}
	}
	walk(root)
	return ig
}

func (ig *projectIgnorer) ignored(rel string, directory bool) bool {
	parts := strings.Split(rel, "/")
	if slices.ContainsFunc(parts, isAlwaysExcludedName) {
		return true
	}
	matcher := gitignore.NewMatcher(ig.patterns)
	for i := range parts {
		if matcher.Match(parts[:i+1], directory || i < len(parts)-1) {
			return true
		}
	}
	return false
}
