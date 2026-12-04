package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	E "github.com/sagernet/sing/common/exceptions"

	"github.com/spf13/pflag"
	"howett.net/plist"
)

type devBuildRecord struct {
	Key     string `json:"key"`
	Product int64  `json:"product,omitempty"`
}

func RunDevInstall(root string, rawArgs []string) int {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	checkoutOverride = absRoot

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopSignal := context.AfterFunc(ctx, stop)
	defer stopSignal()

	var opts sideloadFlags
	fs := pflag.NewFlagSet("install", pflag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	stringFlag(fs, &opts.device, "device", "d", "NAME|ID", "")
	opts.passcode.bind(fs, "", "")
	opts.setup.bindAll(fs)
	if err := fs.Parse(rawArgs); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "error: unexpected argument %s\n", quoteJSON(fs.Arg(0)))
		return 2
	}

	if err = devInstallApp(ctx, &opts, absRoot); err != nil {
		if _, ok := errors.AsType[falseResult](err); ok {
			return 1
		}
		var pa promptAborted
		if ctx.Err() != nil || errors.As(err, &pa) || errors.Is(err, context.Canceled) {
			return 130
		}
		if ue, ok := errors.AsType[usageError](err); ok {
			fmt.Fprintln(os.Stderr, "error:", string(ue))
			return 2
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

func devInstallApp(ctx context.Context, opts *sideloadFlags, root string) error {
	if err := validatePasscodeType(opts.passcode); err != nil {
		return err
	}
	goVersion, err := devCapture(ctx, root, "go", "version")
	if err != nil {
		return err
	}
	goSources := []string{
		"Makefile",
		"go.mod",
		"go.sum",
		"api/*.go",
		"api/package.json",
		"internal",
		":!internal/automation/runtime",
		":!*_test.go",
	}
	runtimeSources := []string{
		"Makefile",
		"package.json",
		"bun.lock",
		"bunfig.toml",
		"api",
		"internal/automation/runtime",
		"internal/automation/bundles",
		"internal/automation/rewrite.js",
		"internal/automation/declarations",
	}

	driverProduct := filepath.Join("build", "driver", targetName(), driverExecutableName())
	if err = devBuildStep(ctx, root, "driver", slices.Concat(goSources, []string{
		"cmd/swipt",
		"cmd/swipt-driver",
		"builder/embed.go",
		"builder/src/material-icons.ts",
		"cli/embed.go",
		"cli/locales",
		"cli/package.json",
		"cli/sideload",
	}), []string{goVersion}, driverProduct, func() error {
		return devRun(ctx, root, nil, "make", "driver")
	}); err != nil {
		return err
	}

	promptOpts := opts.promptOptions()
	dev, err := selectTargetDevice(ctx, promptOpts, targetQuery{required: false, virtual: true, checkSupport: true})
	if err != nil {
		return err
	}

	if dev.platform == "android" {
		current, err := androidSwiptApp(ctx, dev.android)
		if err != nil {
			return err
		}
		passcode, err := resolveInstallPasscode(ctx, opts, promptOpts, dev, current)
		if err != nil {
			return err
		}
		if err = devRun(ctx, root, nil, "bun", "install", "--frozen-lockfile"); err != nil {
			return err
		}
		if err = devBuildStep(ctx, root, "runtime", runtimeSources, nil, "", func() error {
			return devRun(ctx, root, nil, "make", "runtime")
		}); err != nil {
			return err
		}
		androidAar := "android/app/libs/libswipt.aar"
		if err = devBuildStep(ctx, root, "lib_android", slices.Concat(goSources, []string{":!internal/cli", "libswipt"}), []string{goVersion}, androidAar, func() error {
			return devRun(ctx, root, nil, "make", "-o", "runtime", "lib_android")
		}); err != nil {
			return err
		}
		aarMtime := devModifiedMillis(root, androidAar)
		var aarMtimeStr string
		if aarMtime > 0 {
			aarMtimeStr = strconv.FormatInt(aarMtime, 10)
		}
		androidApkRel := "android/app/build/outputs/apk/debug/Swipt-debug.apk"
		if err = devBuildStep(ctx, root, "app_android", []string{
			"Makefile",
			"package.json",
			"bun.lock",
			"android",
			"internal/android",
			"internal/automation/runtime",
		}, []string{goVersion, aarMtimeStr}, androidApkRel, func() error {
			return devRun(ctx, root, nil, "make", "-o", "lib_android", "build_android")
		}); err != nil {
			return err
		}
		metaBytes, err := os.ReadFile(filepath.Join(root, "android/app/build/outputs/apk/debug/output-metadata.json"))
		if err != nil {
			return err
		}
		var metadata struct {
			Elements []struct {
				VersionCode int `json:"versionCode"`
			} `json:"elements"`
		}
		if err = json.Unmarshal(metaBytes, &metadata); err != nil || len(metadata.Elements) == 0 {
			return E.New("invalid Android output-metadata.json")
		}
		return installAndOpenApp(ctx, opts.setup, dev, swiptBundleID, current, filepath.Join(root, androidApkRel), metadata.Elements[0].VersionCode, passcode, true)
	}

	xcodeVer, err := devCapture(ctx, root, "xcodebuild", "-version")
	if err != nil {
		return err
	}
	toolchainInputs := []string{goVersion, xcodeVer}
	apps, err := listSwiptApps(ctx, dev.ios)
	if err != nil {
		return err
	}
	var current *iosApplication
	for i := range apps {
		if apps[i].BundleIdentifier == swiptBundleID {
			appCopy := apps[i].iosApplication
			current = &appCopy
			break
		}
	}
	passcode, err := resolveInstallPasscode(ctx, opts, promptOpts, dev, current)
	if err != nil {
		return err
	}
	var xcodeFlags []string
	if envFlags := os.Getenv("XCODEBUILD_FLAGS"); envFlags != "" {
		xcodeFlags = append(xcodeFlags, envFlags)
	}
	if dev.ios.Virtual {
		xcodeFlags = append(xcodeFlags, "CODE_SIGNING_ALLOWED=NO")
	}
	iosAppRel := "build/DerivedData/Build/Products/Debug-iphoneos/Swipt.app"
	infoRel := filepath.Join(iosAppRel, "Info.plist")

	if err = devRun(ctx, root, nil, "bun", "install", "--frozen-lockfile"); err != nil {
		return err
	}
	if err = devBuildStep(ctx, root, "runtime", runtimeSources, nil, "", func() error {
		return devRun(ctx, root, nil, "make", "runtime")
	}); err != nil {
		return err
	}
	if err = devBuildStep(ctx, root, "lib", slices.Concat(goSources, []string{":!internal/cli", "libswipt"}), toolchainInputs, "Frameworks/LibSwipt.xcframework/Info.plist", func() error {
		return devRun(ctx, root, nil, "make", "-o", "runtime", "lib")
	}); err != nil {
		return err
	}
	if err = devBuildStep(ctx, root, "app", []string{
		".",
		":!.github",
		":!cli",
		":!cmd",
		":!dev",
		":!internal/cli",
		":!android",
		":!internal/android",
		":!*.md",
		":!LICENSE",
		":!.gitignore",
		":!.golangci.yml",
		":!.prettierignore",
		":!*_test.go",
	}, slices.Concat(toolchainInputs, xcodeFlags), infoRel, func() error {
		return devRun(ctx, root, []string{"XCODEBUILD_FLAGS=" + strings.Join(xcodeFlags, " ")}, "make", "build_ios")
	}); err != nil {
		return err
	}

	infoBytes, err := os.ReadFile(filepath.Join(root, infoRel))
	if err != nil {
		return err
	}
	var infoPlist struct {
		CFBundleVersion string `plist:"CFBundleVersion"`
	}
	if _, err = plist.Unmarshal(infoBytes, &infoPlist); err != nil {
		return err
	}
	version, err := strconv.Atoi(strings.TrimSpace(infoPlist.CFBundleVersion))
	if err != nil {
		return err
	}
	return installAndOpenApp(ctx, opts.setup, dev, swiptBundleID, current, filepath.Join(root, iosAppRel), version, passcode, true)
}

func devRun(ctx context.Context, root string, extraEnv []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return E.Cause(err, strings.Join(append([]string{name}, args...), " "))
	}
	return nil
}

func devCapture(ctx context.Context, root string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", E.Cause(err, strings.Join(append([]string{name}, args...), " "))
	}
	return string(out), nil
}

func devCommittedTree(ctx context.Context, root string, paths []string) (string, bool, error) {
	statusArgs := append([]string{"status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none", "--"}, paths...)
	status, err := devCapture(ctx, root, "git", statusArgs...)
	if err != nil {
		return "", false, err
	}
	if status != "" {
		return "", false, nil
	}
	lsArgs := append([]string{"ls-files", "--stage", "--"}, paths...)
	files, err := devCapture(ctx, root, "git", lsArgs...)
	if err != nil {
		return "", false, err
	}
	return files, true, nil
}

func devModifiedMillis(root string, rel string) int64 {
	if rel == "" {
		return 0
	}
	info, err := os.Stat(filepath.Join(root, rel))
	if err != nil {
		return 0
	}
	return info.ModTime().UnixMilli()
}

func devBuildStep(ctx context.Context, root string, name string, paths []string, inputs []string, product string, command func() error) error {
	recordsFile := filepath.Join(root, "build", "dev-install.json")
	records := make(map[string]devBuildRecord)
	if data, err := os.ReadFile(recordsFile); err == nil {
		_ = json.Unmarshal(data, &records)
	}
	saveRecords := func() error {
		if err := os.MkdirAll(filepath.Dir(recordsFile), 0o755); err != nil {
			return err
		}
		encoded, err := marshalJSONString(records, "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(recordsFile, []byte(encoded+"\n"), 0o644)
	}

	files, clean, err := devCommittedTree(ctx, root, paths)
	if err != nil {
		return err
	}
	var key string
	if clean {
		sum := sha256.Sum256([]byte(strings.Join(append([]string{files}, inputs...), "\x00")))
		key = hex.EncodeToString(sum[:])
	}
	if prev, ok := records[name]; ok && key != "" && prev.Key == key && prev.Product == devModifiedMillis(root, product) {
		fmt.Println(name, "is up to date")
		return nil
	}
	delete(records, name)
	if err = saveRecords(); err != nil {
		return err
	}
	if err = command(); err != nil {
		return err
	}
	if key != "" {
		afterFiles, afterClean, afterErr := devCommittedTree(ctx, root, paths)
		if afterErr == nil && afterClean && afterFiles == files {
			records[name] = devBuildRecord{Key: key, Product: devModifiedMillis(root, product)}
			return saveRecords()
		}
	}
	return nil
}
