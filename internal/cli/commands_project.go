package cli

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/api"
	builderdata "github.com/swipt-automation/swipt/builder"
	"github.com/swipt-automation/swipt/internal/proto"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"
)

const (
	projectRebuildDelay = 300 * time.Millisecond
	projectLogReconnect = 2 * time.Second
)

var (
	swipletIDPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	slugCleanPattern    = regexp.MustCompile(`[^a-z0-9._-]+`)
	materialItemPattern = regexp.MustCompile(`"([^"]+)"`)
	winSafeQuoteRegex   = regexp.MustCompile(`^[\w.:\\/-]+$`)
	unixSafeQuoteRegex  = regexp.MustCompile(`^[\w@%+=:,./-]+$`)

	materialIconsSet = sync.OnceValue(func() map[string]bool {
		matches := materialItemPattern.FindAllStringSubmatch(builderdata.MaterialIcons, -1)
		set := make(map[string]bool, len(matches))
		for _, m := range matches {
			set[m[1]] = true
		}
		return set
	})
)

type orderedField struct {
	key string
	val any
}

type orderedObject []orderedField

func (o orderedObject) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, field := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(field.key)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(field.val)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func parseOrderedObject(data []byte) (orderedObject, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, E.New("expected JSON object")
	}
	var out orderedObject
	for dec.More() {
		keyTok, kErr := dec.Token()
		if kErr != nil {
			return nil, kErr
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, E.New("expected string key")
		}
		var raw json.RawMessage
		if err = dec.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, orderedField{key: key, val: raw})
	}
	return out, nil
}

func expandGlobBraces(pattern string) []string {
	inClass := false
	depth := 0
	openIdx := -1
	var commas []int
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '[':
			if depth == 0 {
				inClass = true
			}
		case ']':
			if depth == 0 {
				inClass = false
			}
		case '{':
			if !inClass {
				if depth == 0 {
					openIdx = i
					commas = nil
				}
				depth++
			}
		case ',':
			if !inClass && depth == 1 {
				commas = append(commas, i)
			}
		case '}':
			if !inClass && depth > 0 {
				depth--
				if depth == 0 && len(commas) > 0 {
					prefix := pattern[:openIdx]
					suffix := pattern[i+1:]
					var out []string
					start := openIdx + 1
					for _, c := range append(commas, i) {
						out = append(out, expandGlobBraces(prefix+pattern[start:c]+suffix)...)
						start = c + 1
					}
					return out
				}
			}
		}
	}
	return []string{pattern}
}

func compileWorkspaceGlob(pattern string) (*regexp.Regexp, int, bool, error) {
	clean := strings.Trim(strings.TrimPrefix(filepath.ToSlash(pattern), "./"), "/")
	if clean == "" || clean == "." {
		re, err := regexp.Compile(`^\.$`)
		return re, 0, false, err
	}
	rawSegs := strings.Split(clean, "/")
	var segs []string
	for _, s := range rawSegs {
		if s == "" || s == "." {
			continue
		}
		if s == "**" && len(segs) > 0 && segs[len(segs)-1] == "**" {
			continue
		}
		segs = append(segs, s)
	}
	hasGlobstar := slices.Contains(segs, "**")
	var expr strings.Builder
	expr.WriteByte('^')
	needSlash := false
	for i, seg := range segs {
		if seg == "**" {
			switch {
			case i == 0 && len(segs) == 1:
				expr.WriteString(`.+`)
			case i == 0:
				expr.WriteString(`(?:.+/)?`)
				needSlash = false
			case i == len(segs)-1:
				expr.WriteString(`(?:/.*)?`)
				needSlash = false
			default:
				expr.WriteString(`/(?:.+/)?`)
				needSlash = false
			}
			continue
		}
		if needSlash {
			expr.WriteByte('/')
		}
		needSlash = true
		for j := 0; j < len(seg); j++ {
			switch seg[j] {
			case '*':
				expr.WriteString(`[^/]*`)
			case '?':
				expr.WriteString(`[^/]`)
			case '[':
				end := strings.IndexByte(seg[j+1:], ']')
				if end < 0 {
					expr.WriteString(`\[`)
					continue
				}
				classBody := seg[j+1 : j+1+end]
				if strings.HasPrefix(classBody, "!") {
					classBody = "^" + classBody[1:]
				}
				expr.WriteByte('[')
				expr.WriteString(classBody)
				expr.WriteByte(']')
				j += end + 1
			case '\\':
				if j+1 < len(seg) {
					j++
					expr.WriteString(regexp.QuoteMeta(string(seg[j])))
				} else {
					expr.WriteString(`\\`)
				}
			default:
				expr.WriteString(regexp.QuoteMeta(string(seg[j])))
			}
		}
	}
	expr.WriteByte('$')
	re, err := regexp.Compile(expr.String())
	return re, len(segs), hasGlobstar, err
}

func matchWorkspaceDirectories(root string, pattern string) ([]string, error) {
	expanded := expandGlobBraces(pattern)
	type compiledGlob struct {
		re          *regexp.Regexp
		maxDepth    int
		hasGlobstar bool
	}
	compiled := make([]compiledGlob, 0, len(expanded))
	unbounded := false
	maxBoundedDepth := 0
	for _, pat := range expanded {
		re, maxDepth, hasGlobstar, err := compileWorkspaceGlob(pat)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, compiledGlob{re: re, maxDepth: maxDepth, hasGlobstar: hasGlobstar})
		if hasGlobstar {
			unbounded = true
		} else if maxDepth > maxBoundedDepth {
			maxBoundedDepth = maxDepth
		}
	}
	var matched []string
	err := fs.WalkDir(os.DirFS(root), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if rel == "." {
				return walkErr
			}
			return fs.SkipDir
		}
		if !d.IsDir() {
			if d.Type()&os.ModeSymlink != 0 {
				if info, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); statErr == nil && info.IsDir() {
					for _, g := range compiled {
						if g.re.MatchString(rel) {
							matched = append(matched, filepath.FromSlash(rel))
							break
						}
					}
				}
			}
			return nil
		}
		if rel != "." && (d.Name() == ".git" || d.Name() == "node_modules") {
			return fs.SkipDir
		}
		for _, g := range compiled {
			if g.re.MatchString(rel) {
				matched = append(matched, filepath.FromSlash(rel))
				break
			}
		}
		if rel != "." && !unbounded {
			depth := strings.Count(rel, "/") + 1
			if depth >= maxBoundedDepth {
				return fs.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(matched)
	return slices.Compact(matched), nil
}

func swiptPackageVersionRange(sub string) string {
	if checkout := checkoutDirectory(); checkout != "" {
		return "file:" + filepath.Join(checkout, sub)
	}
	ver := packageVersion()
	if strings.Contains(ver, "-") {
		return ver
	}
	return fmt.Sprintf(">=%s-0 <=%s", ver, ver)
}

func swipletIDOf(name string) string {
	lower := strings.ToLower(name)
	slug := slugCleanPattern.ReplaceAllString(lower, "-")
	slug = strings.TrimLeft(slug, "._-")
	if len(slug) > 128 {
		slug = slug[:128]
	}
	slug = strings.TrimRight(slug, "._-")
	if slug == "" {
		return "swiplet"
	}
	return slug
}

func shellQuote(value string) string {
	if runtime.GOOS == "windows" {
		if winSafeQuoteRegex.MatchString(value) {
			return value
		}
		return `"` + value + `"`
	}
	if unixSafeQuoteRegex.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func runProjectCreate(directory string, rawPlatforms string) error {
	var platforms []string
	if rawPlatforms != "" {
		for part := range strings.SplitSeq(rawPlatforms, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "ios" && trimmed != "android" {
				return usageError(t("commands.project.create.invalidPlatforms"))
			}
			if !slices.Contains(platforms, trimmed) {
				platforms = append(platforms, trimmed)
			}
		}
	}
	if len(platforms) == 0 {
		return usageError(t("commands.project.create.invalidPlatforms"))
	}
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	if entries, readErr := os.ReadDir(root); readErr == nil && len(entries) > 0 {
		return E.New(tr("commands.project.create.notEmpty", vars{"directory": directory}))
	}

	name := filepath.Base(root)
	id := swipletIDOf(name)
	iconFields := orderedObject{{"color", "blue"}}
	var platformFields orderedObject
	for _, osName := range platforms {
		if osName == "ios" {
			iconFields = append(iconFields, orderedField{"ios", "sparkles"})
			platformFields = append(platformFields, orderedField{"ios", orderedObject{{"minimumVersion", api.MinimumIOSVersion}}})
		} else {
			iconFields = append(iconFields, orderedField{"android", "auto_awesome"})
			platformFields = append(platformFields, orderedField{"android", orderedObject{{"minimumSDK", api.MinimumAndroidSDK}}})
		}
	}
	devDeps := orderedObject{
		{"@swipt/api", swiptPackageVersionRange("api")},
		{"@swipt/builder", swiptPackageVersionRange("builder")},
		{"@swipt/cli", swiptPackageVersionRange("cli")},
		{"typescript", "^7.0.2"},
	}
	for _, peer := range []string{"@expo/ui", "@types/react", "react"} {
		if ver, ok := api.PeerDependencies[peer]; ok {
			devDeps = append(devDeps, orderedField{peer, ver})
		}
	}
	pkgJSON, err := marshalJSONString(orderedObject{
		{"name", id},
		{"version", "0.1.0"},
		{"private", true},
		{"swiplet", orderedObject{
			{"id", id},
			{"name", name},
			{"versionCode", 1},
			{"icon", iconFields},
			{"platforms", platformFields},
			{"app", "./src/App"},
			{"extension", "./src/extension"},
		}},
		{"scripts", orderedObject{{"build", "swipt project build"}, {"check", "tsc"}}},
		{"dependencies", orderedObject{{"zod", "^4.6.7"}}},
		{"devDependencies", devDeps},
	}, "  ")
	if err != nil {
		return err
	}
	tsconfigJSON, err := marshalJSONString(orderedObject{
		{"compilerOptions", orderedObject{
			{"target", "ES2022"},
			{"module", "ESNext"},
			{"moduleResolution", "Bundler"},
			{"jsx", "react-jsx"},
			{"lib", []string{"ES2023", "DOM"}},
			{"strict", true},
			{"noEmit", true},
			{"skipLibCheck", true},
		}},
	}, "  ")
	if err != nil {
		return err
	}

	files := map[string]string{
		"package.json":        pkgJSON + "\n",
		"tsconfig.json":       tsconfigJSON + "\n",
		".gitignore":          "node_modules/\ndist/\n",
		"src/foreground.d.ts": "export declare function foregroundApp(signal: AbortSignal): Promise<string>;\n",
		"src/extension.ts": `import { defineAction, defineExtension } from "@swipt/api/swiplet";

import { foregroundApp } from "./foreground";

export default defineExtension({
  actions: {
    frontApp: defineAction({
      title: "Find the App in Front",
      run: (_, { signal }) => foregroundApp(signal),
    }),
  },
});
`,
		"src/App.tsx": `import { Button, Column, Host, Text } from "@expo/ui";
import { useState } from "react";
import { actions } from "@swipt/api/swiplet";

import type extension from "./extension";

const { frontApp } = actions<typeof extension>();

export default function App() {
  const [app, setApp] = useState("");
  return (
    <Host style={{ flex: 1 }}>
      <Column spacing={12}>
        <Button label="Find the App in Front" onPress={async () => setApp(await frontApp())} />
        {app === "" ? null : <Text>{app}</Text>}
      </Column>
    </Host>
  );
}
`,
	}
	for _, osName := range platforms {
		if osName == "ios" {
			files["src/foreground.ios.ts"] = `import * as device from "@swipt/api/ios/device";

export const foregroundApp = (signal: AbortSignal) =>
  device.foregroundApplication.get({ signal });
`
		} else {
			files["src/foreground.android.ts"] = `import * as applications from "@swipt/api/android/applications";

export const foregroundApp = (signal: AbortSignal) =>
  applications.foreground.get({ signal });
`
		}
	}
	for relFile, contents := range files {
		fullPath := filepath.Join(root, filepath.FromSlash(relFile))
		if err = os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			return err
		}
		if err = os.WriteFile(fullPath, []byte(contents), 0o644); err != nil {
			return err
		}
	}
	manager := detectPackageManager("")
	fmt.Printf("cd %s\n%s install\n%s run build\n", shellQuote(directory), manager, manager)
	return nil
}

func extractStringField(obj map[string]any, key string, fieldLabel string) (string, bool, error) {
	raw, exists := obj[key]
	if !exists || raw == nil {
		return "", false, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", false, E.New(tr("project.invalidString", vars{"field": fieldLabel}))
	}
	return s, true, nil
}

func parseSourceIcon(raw any) (orderedObject, error) {
	if raw == nil {
		return nil, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, E.New(t("commands.project.source.invalidIcon"))
	}
	allowed := []string{"color", "symbolColor", "ios", "android"}
	for k, v := range obj {
		if _, isStr := v.(string); !isStr || !slices.Contains(allowed, k) {
			return nil, E.New(t("commands.project.source.invalidIcon"))
		}
	}
	if androidSym, hasAndroid := obj["android"].(string); hasAndroid {
		if !materialIconsSet()[androidSym] {
			return nil, E.New(tr("commands.project.source.invalidAndroidSymbol", vars{"symbol": quoteJSON(androidSym)}))
		}
	}
	var out orderedObject
	for _, k := range allowed {
		if v, exists := obj[k]; exists {
			out = append(out, orderedField{k, v})
		}
	}
	return out, nil
}

func parseWorkspacePatterns(raw any) ([]string, error) {
	var field string
	var list []any
	switch typed := raw.(type) {
	case []any:
		field = "workspaces"
		list = typed
	case map[string]any:
		if pkgs, ok := typed["packages"].([]any); ok {
			field = "workspaces.packages"
			list = pkgs
		}
	}
	out := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, E.New(tr("project.invalidString", vars{"field": fmt.Sprintf("%s[%d]", field, i)}))
		}
		out[i] = s
	}
	return out, nil
}

func runProjectSource(root string, given []string) error {
	pkgData, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return err
	}
	var parsedAny any
	if err = json.Unmarshal(pkgData, &parsedAny); err != nil {
		return err
	}
	manifest, _ := parsedAny.(map[string]any)
	if manifest == nil {
		manifest = map[string]any{}
	}
	config, _ := manifest["source"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	name, _, err := extractStringField(config, "name", "source.name")
	if err != nil {
		return err
	}
	imagePath, hasImage, err := extractStringField(config, "image", "source.image")
	if err != nil {
		return err
	}
	rawURL, hasURL, err := extractStringField(config, "url", "source.url")
	if err != nil {
		return err
	}
	localizedNames := make(map[string]string)
	if rawLoc, exists := config["localizedNames"]; exists && rawLoc != nil {
		locMap, ok := rawLoc.(map[string]any)
		if !ok {
			return E.New(t("commands.project.source.invalidLocalizedNames"))
		}
		for k, v := range locMap {
			s, isStr := v.(string)
			if !isStr {
				return E.New(t("commands.project.source.invalidLocalizedNames"))
			}
			localizedNames[k] = s
		}
	}
	icon, err := parseSourceIcon(config["icon"])
	if err != nil {
		return err
	}
	var prefixURL *url.URL
	if hasURL {
		normalized := rawURL
		if !strings.HasSuffix(normalized, "/") {
			normalized += "/"
		}
		parsedURL, urlErr := url.Parse(normalized)
		if urlErr != nil || !parsedURL.IsAbs() || parsedURL.Host == "" {
			return E.New(t("commands.project.source.invalidURL"))
		}
		prefixURL = parsedURL
	}
	workspaces, err := parseWorkspacePatterns(manifest["workspaces"])
	if err != nil {
		return err
	}

	var files []string
	if len(given) > 0 {
		for _, g := range given {
			abs, absErr := filepath.Abs(g)
			if absErr != nil {
				return absErr
			}
			files = append(files, abs)
		}
	} else {
		for _, pattern := range workspaces {
			relDirs, globErr := matchWorkspaceDirectories(root, pattern)
			if globErr != nil {
				return globErr
			}
			for _, dir := range relDirs {
				wsPkgPath := filepath.Join(root, dir, "package.json")
				wsData, rErr := os.ReadFile(wsPkgPath)
				if rErr != nil {
					continue
				}
				var wsManifest map[string]any
				if json.Unmarshal(wsData, &wsManifest) != nil {
					continue
				}
				swField, _ := wsManifest["swiplet"].(map[string]any)
				if swField == nil {
					continue
				}
				id, ok := swField["id"].(string)
				if !ok {
					continue
				}
				built := filepath.Join(root, dir, "dist", id+".swiplet")
				if !isRegularFile(built) {
					relBuilt, _ := filepath.Rel(root, built)
					return E.New(tr("commands.project.source.notBuilt", vars{
						"file":      relBuilt,
						"directory": filepath.ToSlash(dir),
					}))
				}
				files = append(files, built)
			}
		}
	}
	if len(files) == 0 {
		return E.New(t("commands.project.source.noWorkspaces"))
	}

	type parsedArchive struct {
		file     string
		id       string
		manifest orderedObject
		data     []byte
	}
	var orderedIDs []string
	byID := make(map[string]parsedArchive)
	for _, f := range files {
		data, rErr := os.ReadFile(f)
		if rErr != nil {
			return rErr
		}
		zr, zErr := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if zErr != nil {
			return E.Cause(zErr, f)
		}
		var manifestBytes []byte
		for _, zf := range zr.File {
			if zf.Name == "manifest.json" {
				rc, openErr := zf.Open()
				if openErr != nil {
					return E.Cause(openErr, f)
				}
				manifestBytes, openErr = io.ReadAll(rc)
				_ = rc.Close()
				if openErr != nil {
					return E.Cause(openErr, f)
				}
				break
			}
		}
		if manifestBytes == nil {
			return E.New(f, " has no manifest.json")
		}
		var swManifest map[string]any
		orderedManifest, ordErr := parseOrderedObject(manifestBytes)
		if json.Unmarshal(manifestBytes, &swManifest) != nil || swManifest == nil || ordErr != nil {
			return E.New(f, " has no valid swiplet id in its manifest")
		}
		id, ok := swManifest["id"].(string)
		if !ok || !swipletIDPattern.MatchString(id) {
			return E.New(f, " has no valid swiplet id in its manifest")
		}
		if first, dup := byID[id]; dup {
			return E.New(tr("commands.project.source.duplicateID", vars{
				"id":     id,
				"first":  first.file,
				"second": f,
			}))
		}
		orderedIDs = append(orderedIDs, id)
		byID[id] = parsedArchive{file: f, id: id, manifest: orderedManifest, data: data}
	}

	var imageName string
	var imageData []byte
	if hasImage {
		imageName = filepath.Base(imagePath)
		var imgErr error
		imageData, imgErr = os.ReadFile(filepath.Join(root, imagePath))
		if imgErr != nil {
			return imgErr
		}
	}

	located := func(itemName string) string {
		if prefixURL == nil {
			return itemName
		}
		ref, _ := url.Parse(itemName)
		return prefixURL.ResolveReference(ref).String()
	}

	dist := filepath.Join(root, "dist")
	if err = os.RemoveAll(dist); err != nil {
		return err
	}
	if err = os.MkdirAll(dist, 0o755); err != nil {
		return err
	}

	entries := make([]orderedObject, len(orderedIDs))
	for i, id := range orderedIDs {
		arc := byID[id]
		archiveName := id + ".swiplet"
		if err = os.WriteFile(filepath.Join(dist, archiveName), arc.data, 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(arc.data)
		var entry orderedObject
		for _, field := range arc.manifest {
			if field.key != "url" && field.key != "size" && field.key != "sha256" {
				entry = append(entry, field)
			}
		}
		entry = append(entry,
			orderedField{"url", located(archiveName)},
			orderedField{"size", len(arc.data)},
			orderedField{"sha256", hex.EncodeToString(sum[:])},
		)
		entries[i] = entry
	}
	if hasImage {
		if err = os.WriteFile(filepath.Join(dist, imageName), imageData, 0o644); err != nil {
			return err
		}
	}

	var indexObj orderedObject
	if name != "" {
		indexObj = append(indexObj, orderedField{"name", name})
	}
	if len(localizedNames) > 0 {
		indexObj = append(indexObj, orderedField{"localizedNames", localizedNames})
	}
	if icon != nil {
		indexObj = append(indexObj, orderedField{"icon", icon})
	}
	if hasImage {
		indexObj = append(indexObj, orderedField{"image", located(imageName)})
	}
	indexObj = append(indexObj, orderedField{"swiplets", entries})

	outJSON, err := marshalJSONString(indexObj, "  ")
	if err != nil {
		return err
	}
	outFile := filepath.Join(dist, "swiplets.json")
	if err = os.WriteFile(outFile, []byte(outJSON+"\n"), 0o644); err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	relOut, err := filepath.Rel(cwd, outFile)
	if err != nil {
		relOut = outFile
	}
	fmt.Println(relOut)
	return nil
}

func resolveBuilderScript(projectRoot string) (string, error) {
	dir := projectRoot
	for range 8 {
		candidate := filepath.Join(dir, "node_modules", "@swipt", "builder", "dist", "builder.js")
		if isRegularFile(candidate) {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if checkout := checkoutDirectory(); checkout != "" {
		candidate := filepath.Join(checkout, "builder", "dist", "builder.js")
		if isRegularFile(candidate) {
			return candidate, nil
		}
	}
	if pkgDir := findNodeModulePackage("@swipt/builder"); pkgDir != "" {
		candidate := filepath.Join(pkgDir, "dist", "builder.js")
		if isRegularFile(candidate) {
			return candidate, nil
		}
	}
	installCmd := "npm install -D @swipt/builder"
	switch detectPackageManager(projectRoot) {
	case "bun":
		installCmd = "bun add -d @swipt/builder"
	case "pnpm":
		installCmd = "pnpm add -D @swipt/builder"
	case "yarn":
		installCmd = "yarn add -D @swipt/builder"
	}
	return "", E.New(`@swipt/builder is not installed; run "` + installCmd + `" in the project`)
}

func detectPackageManager(projectRoot string) string {
	if ua := os.Getenv("npm_config_user_agent"); ua != "" {
		if first, _, _ := strings.Cut(ua, "/"); first != "" {
			return first
		}
	}
	if projectRoot != "" {
		dir := projectRoot
		for range 8 {
			for _, pair := range [][2]string{
				{"bun.lock", "bun"},
				{"bun.lockb", "bun"},
				{"pnpm-lock.yaml", "pnpm"},
				{"yarn.lock", "yarn"},
				{"package-lock.json", "npm"},
			} {
				if isRegularFile(filepath.Join(dir, pair[0])) {
					return pair[1]
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	for _, name := range []string{"bun", "pnpm", "npm", "yarn"} {
		if _, err := exec.LookPath(name); err == nil {
			return name
		}
	}
	return "bun"
}

func findJSRuntime() (string, error) {
	for _, name := range []string{"bun", "node"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", E.New("Bun or Node.js is required to build swiplet projects")
}

type builtProjectResult struct {
	ID      string `json:"id"`
	Archive string `json:"archive"`
	Digest  string `json:"digest"`
}

type builderEnvelope struct {
	Project *struct {
		ID   string `json:"id"`
		Root string `json:"root"`
	} `json:"project"`
	Result *builtProjectResult `json:"result"`
	Error  string              `json:"error"`
}

func runSingleProjectBuild(ctx context.Context, projectArg string) (builtProjectResult, error) {
	absRoot, err := filepath.Abs(projectArg)
	if err != nil {
		return builtProjectResult{}, err
	}
	runtimeBin, err := findJSRuntime()
	if err != nil {
		return builtProjectResult{}, err
	}
	script, err := resolveBuilderScript(absRoot)
	if err != nil {
		return builtProjectResult{}, err
	}
	cmd := exec.CommandContext(ctx, runtimeBin, script, "build", absRoot)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	var env builderEnvelope
	if len(out) > 0 {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		_ = json.Unmarshal([]byte(lines[len(lines)-1]), &env)
	}
	if env.Error != "" {
		return builtProjectResult{}, E.New(env.Error)
	}
	if err != nil {
		return builtProjectResult{}, err
	}
	if env.Result == nil {
		return builtProjectResult{}, E.New("builder returned no result")
	}
	return *env.Result, nil
}

func formatElapsed(d time.Duration) string {
	ms := d.Milliseconds()
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := d.Seconds()
	if sec < 60 {
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", sec), "0"), ".") + "s"
	}
	mins := int(sec) / 60
	rem := sec - float64(mins*60)
	remText := strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", rem), "0"), ".")
	return fmt.Sprintf("%dm%ss", mins, remText)
}

func followProjectStream(ctx context.Context, fatal chan<- error, run func() error) {
	var reported string
	for ctx.Err() == nil {
		err := run()
		if err != nil {
			if isUnauthenticated(err) {
				select {
				case fatal <- err:
				default:
				}
				return
			}
			msg := err.Error()
			if ctx.Err() == nil && msg != reported {
				reported = msg
				fmt.Fprintln(os.Stderr, tr("error", vars{"message": msg}))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(projectLogReconnect):
		}
	}
}

func runProjectDevelop(ctx context.Context, args []string, device string, noLogs bool) error {
	projectArg := "."
	if len(args) > 0 {
		projectArg = args[0]
	}
	absRoot, err := filepath.Abs(projectArg)
	if err != nil {
		return err
	}
	runtimeBin, err := findJSRuntime()
	if err != nil {
		return err
	}
	script, err := resolveBuilderScript(absRoot)
	if err != nil {
		return err
	}

	innerCtx, cancelInner := context.WithCancel(ctx)
	defer cancelInner()

	builderCmd := exec.CommandContext(innerCtx, runtimeBin, script, "watch", absRoot)
	builderCmd.Stderr = os.Stderr
	stdinPipe, err := builderCmd.StdinPipe()
	if err != nil {
		return err
	}
	stdoutPipe, err := builderCmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = builderCmd.Start(); err != nil {
		return err
	}
	defer func() {
		_ = stdinPipe.Close()
		_ = builderCmd.Wait()
	}()

	reader := bufio.NewScanner(stdoutPipe)
	reader.Buffer(make([]byte, 64*1024), 4<<20)
	readReply := func() (builderEnvelope, error) {
		if !reader.Scan() {
			if scanErr := reader.Err(); scanErr != nil {
				return builderEnvelope{}, scanErr
			}
			return builderEnvelope{}, E.New("builder exited unexpectedly")
		}
		var env builderEnvelope
		if err := json.Unmarshal(reader.Bytes(), &env); err != nil {
			return builderEnvelope{}, err
		}
		return env, nil
	}

	initReply, err := readReply()
	if err != nil {
		return err
	}
	if initReply.Error != "" {
		return E.New(initReply.Error)
	}
	if initReply.Project == nil {
		return E.New("builder did not report project metadata")
	}
	swipletID := initReply.Project.ID
	root := initReply.Project.Root

	client, err := attachSession(ctx, device)
	if err != nil {
		return err
	}

	fatalCh := make(chan error, 1)
	go followProjectStream(innerCtx, fatalCh, func() error {
		return invokeServerStream[proto.WatchServicesResponse](innerCtx, client, "/swipt.SwipletService/WatchServices", &proto.WatchServicesRequest{}, func(resp *proto.WatchServicesResponse) error {
			if resp.SwipletId == swipletID && resp.Service.GetStatus() == proto.ServiceStatus_SERVICE_STATUS_FAILED {
				fmt.Fprintf(os.Stderr, "%s: %s\n", resp.SwipletId, serviceText(resp.Service))
			}
			return nil
		})
	})
	if !noLogs {
		go followProjectStream(innerCtx, fatalCh, func() error {
			return invokeServerStream[proto.ReadLogsResponse](innerCtx, client, "/swipt.LogService/ReadLogs", &proto.ReadLogsRequest{
				SwipletId: swipletID,
				Follow:    true,
			}, func(resp *proto.ReadLogsResponse) error {
				printLog(resp.Entry, false)
				return nil
			})
		})
	}

	var deployedDigest string
	cycle := func() error {
		started := time.Now()
		if _, wErr := io.WriteString(stdinPipe, "build\n"); wErr != nil {
			return wErr
		}
		reply, rErr := readReply()
		if rErr != nil {
			return rErr
		}
		if reply.Error != "" {
			if innerCtx.Err() == nil {
				printCLIError(E.New(reply.Error), targetURLFrom(ctx), "")
			}
			return nil
		}
		built := reply.Result
		if built.Digest == deployedDigest {
			fmt.Fprintln(os.Stderr, tr("commands.project.develop.unchanged", vars{"elapsed": formatElapsed(time.Since(started))}))
			return nil
		}
		deployResp, dErr := deploySwipletArchive(innerCtx, client, built.Archive)
		if dErr != nil {
			if isUnauthenticated(dErr) {
				return dErr
			}
			if innerCtx.Err() == nil {
				printCLIError(dErr, targetURLFrom(ctx), "deploy")
			}
			return nil
		}
		deployedDigest = built.Digest
		printDeployedSwiplet(deployResp, false)
		fmt.Fprintln(os.Stderr, tr("commands.project.develop.deployed", vars{
			"elapsed":   formatElapsed(time.Since(started)),
			"directory": root,
		}))
		return nil
	}

	if err = cycle(); err != nil {
		return err
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	ignorer := newProjectIgnorer(root)
	watchDirs := func(startDir string) {
		_ = filepath.WalkDir(startDir, func(p string, d os.DirEntry, _ error) error {
			if d == nil || !d.IsDir() {
				return nil
			}
			rel := projectRelativePath(root, p)
			if rel != "" && ignorer.ignored(rel, true) {
				return filepath.SkipDir
			}
			_ = watcher.Add(p)
			return nil
		})
	}
	watchDirs(root)

	var debounce *time.Timer
	var debounceCh <-chan time.Time
	for {
		select {
		case <-innerCtx.Done():
			if debounce != nil {
				debounce.Stop()
			}
			return nil
		case fatalErr := <-fatalCh:
			if debounce != nil {
				debounce.Stop()
			}
			return fatalErr
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if filepath.Base(ev.Name) == ".gitignore" {
				ignorer = newProjectIgnorer(root)
			}
			isDir := false
			if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
				isDir = true
			}
			rel := projectRelativePath(root, ev.Name)
			if rel == "" || ignorer.ignored(rel, isDir) {
				continue
			}
			if isDir && ev.Has(fsnotify.Create) {
				watchDirs(ev.Name)
			}
			if debounce != nil {
				debounce.Stop()
			}
			debounce = time.NewTimer(projectRebuildDelay)
			debounceCh = debounce.C
		case wErr, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			printCLIError(wErr, targetURLFrom(ctx), "watch the project")
		case <-debounceCh:
			debounceCh = nil
			if cErr := cycle(); cErr != nil {
				return cErr
			}
		}
	}
}

func projectCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: t("commands.project.description"),
	}

	var platforms string
	createCmd := &cobra.Command{
		Use:   "create DIRECTORY --platforms OS[,OS]",
		Short: t("commands.project.create.description"),
		Args:  exactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runProjectCreate(args[0], platforms)
		},
	}
	stringFlag(createCmd.Flags(), &platforms, "platforms", "", "OS[,OS]", t("commands.project.create.platforms"))

	buildCmd := &cobra.Command{
		Use:   "build [PROJECT]",
		Short: t("commands.project.build.description"),
		Args:  rangeArgs(0, 1),
		RunE: func(c *cobra.Command, args []string) error {
			arg := "."
			if len(args) > 0 {
				arg = args[0]
			}
			built, err := runSingleProjectBuild(c.Context(), arg)
			if err != nil {
				return err
			}
			cwd, _ := os.Getwd()
			rel, err := filepath.Rel(cwd, built.Archive)
			if err != nil {
				rel = built.Archive
			}
			fmt.Println(rel)
			return nil
		},
	}

	sourceCmd := &cobra.Command{
		Use:   "source [SWIPLET...]",
		Short: t("commands.project.source.description"),
		Args:  minArgs(0),
		RunE: func(_ *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			return runProjectSource(cwd, args)
		},
	}

	var deployDevice string
	deployCmd := &cobra.Command{
		Use:   "deploy [PROJECT]",
		Short: t("commands.project.deploy.description"),
		Args:  rangeArgs(0, 1),
		RunE: func(c *cobra.Command, args []string) error {
			arg := "."
			if len(args) > 0 {
				arg = args[0]
			}
			built, err := runSingleProjectBuild(c.Context(), arg)
			if err != nil {
				return err
			}
			client, err := attachSession(c.Context(), deployDevice)
			if err != nil {
				return err
			}
			resp, err := deploySwipletArchive(c.Context(), client, built.Archive)
			if err != nil {
				return err
			}
			printDeployedSwiplet(resp, true)
			return nil
		},
	}
	stringFlag(deployCmd.Flags(), &deployDevice, "device", "d", "NAME|URL", t("flags.device"))

	var developDevice string
	var noLogs bool
	developCmd := &cobra.Command{
		Use:   "develop [PROJECT]",
		Short: t("commands.project.develop.description"),
		Args:  rangeArgs(0, 1),
		RunE: func(c *cobra.Command, args []string) error {
			return runProjectDevelop(c.Context(), args, developDevice, noLogs)
		},
	}
	stringFlag(developCmd.Flags(), &developDevice, "device", "d", "NAME|URL", t("flags.device"))
	developCmd.Flags().BoolVar(&noLogs, "no-logs", false, t("commands.project.develop.quiet"))

	cmd.AddCommand(createCmd, buildCmd, sourceCmd, deployCmd, developCmd)
	return cmd
}
