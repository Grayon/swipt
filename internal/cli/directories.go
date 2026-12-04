package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	clidata "github.com/swipt-automation/swipt/cli"
)

var checkoutOverride string

var (
	configDirectory = sync.OnceValue(func() string {
		home, _ := os.UserHomeDir()
		if runtime.GOOS == "windows" {
			base := os.Getenv("APPDATA")
			if base == "" {
				base = filepath.Join(home, "AppData", "Roaming")
			}
			return filepath.Join(base, "swipt")
		}
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		return filepath.Join(base, "swipt")
	})

	cacheDirectory = sync.OnceValue(func() string {
		home, _ := os.UserHomeDir()
		if runtime.GOOS == "windows" {
			base := os.Getenv("LOCALAPPDATA")
			if base == "" {
				base = filepath.Join(home, "AppData", "Local")
			}
			return filepath.Join(base, "swipt")
		}
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			base = filepath.Join(home, ".cache")
		}
		return filepath.Join(base, "swipt")
	})

	executableDirectory = sync.OnceValue(func() string {
		exe, err := os.Executable()
		if err != nil {
			return ""
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		return filepath.Dir(exe)
	})

	checkoutDirectory = sync.OnceValue(func() string {
		if checkoutOverride != "" {
			return checkoutOverride
		}
		var starts []string
		if exeDir := executableDirectory(); exeDir != "" {
			starts = append(starts, exeDir)
		}
		if _, callerFile, _, ok := runtime.Caller(0); ok && filepath.IsAbs(callerFile) {
			starts = append(starts, filepath.Dir(callerFile))
		}
		for _, start := range starts {
			dir := start
			for range 5 {
				if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
					if _, err := os.Stat(filepath.Join(dir, "cli", "package.json")); err == nil {
						return dir
					}
				}
				parent := filepath.Dir(dir)
				if parent == dir {
					break
				}
				dir = parent
			}
		}
		return ""
	})

	packageVersion = sync.OnceValue(func() string {
		if dir := executableDirectory(); dir != "" {
			for _, candidate := range []string{
				filepath.Join(dir, "package.json"),
				filepath.Join(dir, "..", "package.json"),
			} {
				if content, err := os.ReadFile(candidate); err == nil {
					var manifest struct {
						Name    string `json:"name"`
						Version string `json:"version"`
					}
					if json.Unmarshal(content, &manifest) == nil && manifest.Version != "" &&
						(manifest.Name == "@swipt/cli" || len(manifest.Name) > 14 && manifest.Name[:14] == "@swipt/driver-") {
						return manifest.Version
					}
				}
			}
		}
		content, err := clidata.Assets.ReadFile("package.json")
		if err != nil {
			return "0.0.0"
		}
		var manifest struct {
			Version string `json:"version"`
		}
		_ = json.Unmarshal(content, &manifest)
		return manifest.Version
	})
)

func targetName() string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	}
	osName := runtime.GOOS
	if osName == "windows" {
		osName = "win32"
	}
	return osName + "-" + arch
}
