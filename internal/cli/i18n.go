package cli

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	clidata "github.com/swipt-automation/swipt/cli"

	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

type vars map[string]any

var (
	appleLangPattern   = regexp.MustCompile(`[A-Za-z][\w-]*`)
	windowsRegPattern  = regexp.MustCompile(`(?m)^\s+\S+\s+REG_MULTI_SZ\s+(.*?)\s*$`)
	interpolatePattern = regexp.MustCompile(`\{\{(\w+)\}\}`)

	localeState = sync.OnceValue(func() struct {
		lang     string
		langTag  language.Tag
		messages map[string]any
		fallback map[string]any
	} {
		entries, _ := fs.ReadDir(clidata.Assets, "locales")
		supported := make(map[string]bool, len(entries))
		for _, entry := range entries {
			if entry.IsDir() {
				supported[entry.Name()] = true
			}
		}
		selected := detectLanguage(supported)
		tag, err := language.Parse(selected)
		if err != nil {
			tag = language.English
		}
		fallback := loadTranslation("en")
		messages := fallback
		if selected != "en" {
			messages = loadTranslation(selected)
		}
		return struct {
			lang     string
			langTag  language.Tag
			messages map[string]any
			fallback map[string]any
		}{
			lang:     selected,
			langTag:  tag,
			messages: messages,
			fallback: fallback,
		}
	})
)

func loadTranslation(lang string) map[string]any {
	content, err := clidata.Assets.ReadFile(path.Join("locales", lang, "translation.json"))
	if err != nil {
		return map[string]any{}
	}
	var parsed map[string]any
	if err = json.Unmarshal(content, &parsed); err != nil {
		return map[string]any{}
	}
	return parsed
}

func environmentLanguages() ([]string, bool) {
	locale := os.Getenv("LC_ALL")
	if locale == "" {
		locale = os.Getenv("LC_MESSAGES")
	}
	if locale == "" {
		locale = os.Getenv("LANG")
	}
	if locale == "" {
		return nil, false
	}
	if locale == "C" || locale == "POSIX" ||
		strings.HasPrefix(locale, "C.") || strings.HasPrefix(locale, "C@") ||
		strings.HasPrefix(locale, "POSIX.") || strings.HasPrefix(locale, "POSIX@") {
		return []string{}, true
	}
	var out []string
	for part := range strings.SplitSeq(os.Getenv("LANGUAGE"), ":") {
		if part != "" {
			out = append(out, part)
		}
	}
	return append(out, locale), true
}

func systemLanguages() []string {
	switch runtime.GOOS {
	case "darwin":
		output, err := exec.Command("defaults", "read", "-g", "AppleLanguages").Output()
		if err != nil {
			return nil
		}
		return appleLangPattern.FindAllString(string(output), -1)
	case "windows":
		query := func(key string, name string) []string {
			output, err := exec.Command("reg", "query", key, "/v", name).Output()
			if err != nil {
				return nil
			}
			match := windowsRegPattern.FindSubmatch(output)
			if match == nil {
				return nil
			}
			return strings.Split(string(match[1]), `\0`)
		}
		preferred := query(`HKEY_CURRENT_USER\Control Panel\Desktop`, "PreferredUILanguages")
		if preferred == nil {
			preferred = query(`HKEY_LOCAL_MACHINE\SYSTEM\CurrentControlSet\Control\MUI\Settings`, "PreferredUILanguages")
		}
		return slices.Concat(preferred, query(`HKEY_CURRENT_USER\Control Panel\International\User Profile`, "Languages"))
	default:
		return nil
	}
}

func matchSupportedLanguage(raw string, supported map[string]bool) string {
	cleaned := raw
	if idx := strings.IndexAny(cleaned, ".@"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	cleaned = strings.ReplaceAll(cleaned, "_", "-")
	if cleaned == "" {
		return ""
	}
	rawBase, _, _ := strings.Cut(strings.ToLower(cleaned), "-")
	tag, err := language.Parse(cleaned)
	if err != nil {
		return ""
	}
	baseTag, _ := tag.Base()
	scriptTag, _ := tag.Script()
	regionTag, _ := tag.Region()
	lang := baseTag.String()
	if rawBase == "no" {
		lang = "no"
	}
	region := regionTag.String()
	script := scriptTag.String()
	var variant string
	switch lang {
	case "es":
		if region == "ES" {
			variant = "es"
		} else {
			variant = "es-419"
		}
	case "no":
		variant = "nb"
	case "pt":
		variant = "pt-PT"
	}
	for _, candidate := range []string{
		lang + "-" + region,
		lang + "-" + script,
		variant,
		lang,
	} {
		if candidate != "" && supported[candidate] {
			return candidate
		}
	}
	return ""
}

func detectLanguage(supported map[string]bool) string {
	candidates, ok := environmentLanguages()
	if !ok {
		candidates = systemLanguages()
	}
	for _, candidate := range candidates {
		if matched := matchSupportedLanguage(candidate, supported); matched != "" {
			return matched
		}
	}
	return "en"
}

func pluralSuffix(tag language.Tag, count int) string {
	switch plural.Cardinal.MatchPlural(tag, count, 0, 0, 0, 0) {
	case plural.Zero:
		return "zero"
	case plural.One:
		return "one"
	case plural.Two:
		return "two"
	case plural.Few:
		return "few"
	case plural.Many:
		return "many"
	default:
		return "other"
	}
}

func lookupPath(tree map[string]any, key string) (string, bool) {
	parts := strings.Split(key, ".")
	current := any(tree)
	for _, part := range parts {
		node, ok := current.(map[string]any)
		if !ok {
			return "", false
		}
		current, ok = node[part]
		if !ok {
			return "", false
		}
	}
	text, ok := current.(string)
	return text, ok
}

func resolveTemplate(key string, values vars) string {
	state := localeState()
	countVal, hasCount := values["count"]
	var count int
	if hasCount {
		switch v := countVal.(type) {
		case int:
			count = v
		case int64:
			count = int(v)
		case uint32:
			count = int(v)
		}
	}
	lookup := func(dict map[string]any, tag language.Tag) (string, bool) {
		if hasCount {
			form := pluralSuffix(tag, count)
			if text, ok := lookupPath(dict, key+"_"+form); ok {
				return text, true
			}
			if form != "other" {
				if text, ok := lookupPath(dict, key+"_other"); ok {
					return text, true
				}
			}
		}
		return lookupPath(dict, key)
	}
	if text, ok := lookup(state.messages, state.langTag); ok {
		return text
	}
	if text, ok := lookup(state.fallback, language.English); ok {
		return text
	}
	return key
}

func t(key string) string {
	return resolveTemplate(key, nil)
}

func tr(key string, values vars) string {
	template := resolveTemplate(key, values)
	if len(values) == 0 {
		return template
	}
	return interpolatePattern.ReplaceAllStringFunc(template, func(match string) string {
		name := match[2 : len(match)-2]
		val, exists := values[name]
		if !exists || val == nil {
			return ""
		}
		return fmt.Sprint(val)
	})
}

func expirationText(at time.Time) string {
	hours := time.Until(at).Hours()
	days := int(math.Round(hours / 24))
	var value int
	var unitIndex int
	switch {
	case hours < 24:
		value = max(int(math.Round(hours)), 1)
		unitIndex = 0
	case days < 7:
		value = days
		unitIndex = 1
	case days < 30:
		value = int(math.Round(float64(days) / 7))
		unitIndex = 2
	case days < 365:
		value = int(math.Round(float64(days) / 30))
		unitIndex = 3
	default:
		value = int(math.Round(float64(days) / 365))
		unitIndex = 4
	}
	state := localeState()
	units, ok := relativeTimes[state.lang]
	tag := state.langTag
	lang := state.lang
	if !ok {
		units = relativeTimes["en"]
		tag = language.English
		lang = "en"
	}
	unit := units[unitIndex]
	form := pluralSuffix(tag, value)
	template, ok := unit[form]
	if !ok {
		template = unit["other"]
	}
	number := strconv.Itoa(value)
	if digits, hasDigits := relativeDigits[lang]; hasDigits {
		var formatted strings.Builder
		for _, ch := range number {
			if ch >= '0' && ch <= '9' {
				formatted.WriteString(digits[ch-'0'])
			} else {
				formatted.WriteRune(ch)
			}
		}
		number = formatted.String()
	}
	return strings.Replace(template, "{0}", number, 1)
}
