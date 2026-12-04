package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	pluralForms       = []string{"zero", "one", "two", "few", "many", "other"}
	placeholderRegexp = regexp.MustCompile(`\{\{(\w+)\}\}`)
	callKeyRegexp     = regexp.MustCompile(`\b(?:t|tr)\(\s*"([^"]+)"`)
)

func main() {
	root := "."
	if _, err := os.Stat("cli/locales"); err != nil {
		if _, parentErr := os.Stat("../cli/locales"); parentErr == nil {
			root = ".."
		}
	}
	localesDir := filepath.Join(root, "cli", "locales")
	enMap := flattenLocale(filepath.Join(localesDir, "en", "translation.json"))

	enPlurals := make(map[string]bool)
	enBaseKeys := make(map[string][]string)
	for key, val := range enMap {
		if base, suffix, ok := splitPlural(key); ok && enMap[base+"_other"] != "" {
			_ = suffix
			enPlurals[base] = true
			if key == base+"_other" {
				enBaseKeys[base] = extractPlaceholders(val)
			}
		} else {
			enBaseKeys[key] = extractPlaceholders(val)
		}
	}

	usedKeys := collectUsedKeys(
		filepath.Join(root, "internal", "cli"),
		filepath.Join(root, "builder", "src"),
	)

	var problems []string
	for _, used := range slices.Sorted(maps.Keys(usedKeys)) {
		if _, exists := enBaseKeys[used]; !exists {
			problems = append(problems, fmt.Sprintf("missing in en: %s", used))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(enBaseKeys)) {
		if !usedKeys[key] {
			problems = append(problems, fmt.Sprintf("unused key in en: %s", key))
		}
	}

	entries, err := os.ReadDir(localesDir)
	if err != nil {
		fatalf("%v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "en" {
			continue
		}
		lang := entry.Name()
		table := flattenLocale(filepath.Join(localesDir, lang, "translation.json"))
		seenBase := make(map[string]bool)
		hasOther := make(map[string]bool)
		for key, val := range table {
			if base, form, ok := splitPlural(key); ok && enPlurals[base] {
				seenBase[base] = true
				if form == "other" {
					hasOther[base] = true
				}
				allowed := enBaseKeys[base]
				for _, ph := range extractPlaceholders(val) {
					if !slices.Contains(allowed, ph) {
						problems = append(problems, fmt.Sprintf("%s: %s has unknown placeholder {{%s}}", lang, key, ph))
					}
				}
				continue
			}
			expected, exists := enBaseKeys[key]
			if !exists {
				problems = append(problems, fmt.Sprintf("%s: extra key %s", lang, key))
				continue
			}
			seenBase[key] = true
			actual := extractPlaceholders(val)
			if !slices.Equal(actual, expected) {
				problems = append(problems, fmt.Sprintf("%s: %s placeholders %v != %v", lang, key, actual, expected))
			}
		}
		for _, base := range slices.Sorted(maps.Keys(enBaseKeys)) {
			if !seenBase[base] {
				problems = append(problems, fmt.Sprintf("%s: missing key %s", lang, base))
			} else if enPlurals[base] && !hasOther[base] {
				problems = append(problems, fmt.Sprintf("%s: missing %s_other", lang, base))
			}
		}
	}

	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, p)
		}
		os.Exit(1)
	}
}

func splitPlural(key string) (string, string, bool) {
	idx := strings.LastIndexByte(key, '_')
	if idx <= 0 {
		return "", "", false
	}
	suffix := key[idx+1:]
	if !slices.Contains(pluralForms, suffix) {
		return "", "", false
	}
	return key[:idx], suffix, true
}

func extractPlaceholders(text string) []string {
	matches := placeholderRegexp.FindAllStringSubmatch(text, -1)
	var names []string
	for _, m := range matches {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	slices.Sort(names)
	return names
}

func flattenLocale(file string) map[string]string {
	data, err := os.ReadFile(file)
	if err != nil {
		fatalf("%s: %v", file, err)
	}
	var parsed map[string]any
	if err = json.Unmarshal(data, &parsed); err != nil {
		fatalf("%s: %v", file, err)
	}
	out := make(map[string]string)
	var walk func(prefix string, obj map[string]any)
	walk = func(prefix string, obj map[string]any) {
		for k, v := range obj {
			full := k
			if prefix != "" {
				full = prefix + "." + k
			}
			switch typed := v.(type) {
			case string:
				out[full] = typed
			case map[string]any:
				walk(full, typed)
			default:
				fatalf("%s: unexpected non-string at %s", file, full)
			}
		}
	}
	walk("", parsed)
	return out
}

func collectUsedKeys(dirs ...string) map[string]bool {
	used := make(map[string]bool)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			fatalf("%s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".ts") {
				continue
			}
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				fatalf("%s: %v", name, err)
			}
			for _, m := range callKeyRegexp.FindAllStringSubmatch(string(data), -1) {
				used[m[1]] = true
			}
		}
	}
	return used
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
