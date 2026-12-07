package main

import (
	"archive/zip"
	"debug/buildinfo"
	"flag"
	"go/build"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"

	_ "github.com/sagernet/gomobile"
	"github.com/sagernet/sing/common"
	"github.com/swipt-automation/swipt/internal/cmd/toolchain"

	"howett.net/plist"
)

const (
	gomobileModule    = "github.com/sagernet/gomobile"
	iosVersion        = "15.0"
	macOSVersion      = "14.0"
	androidAPI        = "34"
	outputPath        = "Frameworks/LibSwipt.xcframework"
	androidOutputPath = "android/app/libs/libswipt.aar"
	androidPackage    = "io.nekohasekai"
	androidProguard   = "-keep class go.** { *; }\n-keep class io.nekohasekai.libSwipt.** { *; }\n"
)

var iosSystemFrameworks = []string{
	"Accelerate", "AVFoundation", "CoreFoundation", "CoreGraphics", "CoreLocation",
	"CoreMedia", "CoreML", "CoreVideo", "Foundation", "ImageIO", "IOSurface",
	"JavaScriptCore", "QuartzCore", "Security", "SystemConfiguration", "UIKit",
	"UniformTypeIdentifiers", "VideoToolbox", "Vision",
}

func main() {
	target := flag.String("target", "ios,iossimulator,macos", "gomobile bind target, or android")
	flag.Parse()
	binDirectory := filepath.Join(filepath.SplitList(build.Default.GOPATH)[0], "bin")
	gomobileVersion := pinnedGomobileVersion()
	var missingTools []string
	for _, tool := range []string{"gomobile", "gobind"} {
		if !toolInstalled(filepath.Join(binDirectory, tool), gomobileModule+"/cmd/"+tool, gomobileVersion) {
			missingTools = append(missingTools, gomobileModule+"/cmd/"+tool+"@"+gomobileVersion)
		}
	}
	if len(missingTools) > 0 {
		install := exec.Command("go", append([]string{"install", "-v"}, missingTools...)...)
		install.Env = append(os.Environ(), "GOBIN="+binDirectory)
		run(install)
	}

	output, platformArgs := outputPath, []string{"-target", *target, "-iosversion", iosVersion, "-macosversion", macOSVersion}
	ldflags := "-s -w -buildid= -checklinkname=0"
	env := os.Environ()
	android := *target == "android"
	var androidJSC string
	if android {
		output, platformArgs = androidOutputPath, []string{"-target", "android/arm64", "-androidapi", androidAPI, "-javapkg", androidPackage}
		ldflags += " -extldflags=-Wl,-z,max-page-size=16384"
		buildDirectory := toolchain.BuildDirectory()
		toolchain.PruneDownloads(buildDirectory)
		androidTarget := toolchain.Target{OS: "android", Arch: "arm64"}
		env = append(env, toolchain.Environment(buildDirectory, androidTarget)...)
		androidJSC = toolchain.AndroidJSC(buildDirectory, androidTarget)
	}
	err := os.MkdirAll(filepath.Dir(output), 0o755)
	if err != nil {
		log.Fatal(err)
	}
	arguments := append([]string{
		"bind",
		"-v",
		"-trimpath",
		"-buildvcs=false",
		"-ldflags", ldflags,
		"-tags", toolchain.TailscaleOmitTags,
	}, append(platformArgs, "-o", output, "./libswipt")...)
	bind := exec.Command(filepath.Join(binDirectory, "gomobile"), arguments...)
	bind.Env = append(env, "PATH="+binDirectory+string(os.PathListSeparator)+pathValue(env))
	run(bind)
	if android {
		packageAndroidAAR(output, androidJSC)
	} else {
		buildDynamicIOSFrameworks(output)
	}
}

func packageAndroidAAR(path string, jscLibrary string) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		log.Fatal(err)
	}
	jscData, err := os.ReadFile(jscLibrary)
	if err != nil {
		log.Fatal(err)
	}
	temporaryPath := path + ".tmp"
	file, err := os.Create(temporaryPath)
	if err != nil {
		log.Fatal(err)
	}
	writer := zip.NewWriter(file)
	jscEntryName := "jni/arm64-v8a/" + filepath.Base(jscLibrary)
	for _, entry := range reader.File {
		if entry.Name == jscEntryName {
			continue
		}
		if entry.Name != "proguard.txt" {
			if err = writer.Copy(entry); err != nil {
				log.Fatal(err)
			}
			continue
		}
		rules, cErr := writer.Create(entry.Name)
		if cErr != nil {
			log.Fatal(cErr)
		}
		if _, cErr = io.WriteString(rules, androidProguard); cErr != nil {
			log.Fatal(cErr)
		}
	}
	jscWriter, err := writer.CreateHeader(&zip.FileHeader{
		Name:   jscEntryName,
		Method: zip.Deflate,
	})
	if err != nil {
		log.Fatal(err)
	}
	if _, err = jscWriter.Write(jscData); err != nil {
		log.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		log.Fatal(err)
	}
	if err = file.Close(); err != nil {
		log.Fatal(err)
	}
	reader.Close()
	if err = os.Rename(temporaryPath, path); err != nil {
		log.Fatal(err)
	}
}

func buildDynamicIOSFrameworks(xcframework string) {
	infoFile := filepath.Join(xcframework, "Info.plist")
	infoContent, err := os.ReadFile(infoFile)
	if err != nil {
		log.Fatal(err)
	}
	var root map[string]any
	format, err := plist.Unmarshal(infoContent, &root)
	if err != nil {
		log.Fatal(err)
	}
	libraries, _ := root["AvailableLibraries"].([]any)
	changed := false
	for _, item := range libraries {
		lib, ok := item.(map[string]any)
		if !ok || lib["SupportedPlatform"] != "ios" {
			continue
		}
		identifier, _ := lib["LibraryIdentifier"].(string)
		variant, _ := lib["SupportedPlatformVariant"].(string)
		rawArchs, _ := lib["SupportedArchitectures"].([]any)
		archs := make([]string, 0, len(rawArchs))
		for _, a := range rawArchs {
			if s, isStr := a.(string); isStr {
				archs = append(archs, s)
			}
		}
		linkDynamicIOSSlice(filepath.Join(xcframework, identifier, "LibSwipt.framework"), variant == "simulator", archs)
		lib["BinaryPath"] = "LibSwipt.framework/LibSwipt"
		changed = true
	}
	if !changed {
		return
	}
	encoded, err := plist.Marshal(root, format)
	if err != nil {
		log.Fatal(err)
	}
	if err = os.WriteFile(infoFile, encoded, 0o644); err != nil {
		log.Fatal(err)
	}
}

func linkDynamicIOSSlice(frameworkDir string, simulator bool, archs []string) {
	versionDir := filepath.Join(frameworkDir, "Versions", "A")
	staticArchive := filepath.Join(versionDir, "LibSwipt")
	work, err := os.MkdirTemp("", "libswipt-ios-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(work)

	sdk := "iphoneos"
	platform := "iPhoneOS"
	targetSuffix := "-apple-ios" + iosVersion
	if simulator {
		sdk = "iphonesimulator"
		platform = "iPhoneSimulator"
		targetSuffix += "-simulator"
	}

	var frameworkFlags []string
	for _, fw := range iosSystemFrameworks {
		frameworkFlags = append(frameworkFlags, "-framework", fw)
	}

	thinDylibs := make([]string, len(archs))
	for i, arch := range archs {
		inputArchive := staticArchive
		if len(archs) > 1 {
			inputArchive = filepath.Join(work, "LibSwipt-"+arch+".a")
			run(exec.Command("xcrun", "lipo", staticArchive, "-thin", arch, "-output", inputArchive))
		}
		thinDylib := filepath.Join(work, "LibSwipt-"+arch+".dylib")
		args := slices.Concat(
			[]string{
				"--sdk", sdk, "clang",
				"-target", arch + targetSuffix,
				"-dynamiclib",
				"-install_name", "@rpath/LibSwipt.framework/LibSwipt",
				"-Wl,-all_load", inputArchive,
				"-fobjc-arc",
				"-lresolv", "-lsqlite3",
				"-Wl,-S",
			},
			frameworkFlags,
			[]string{"-o", thinDylib},
		)
		run(exec.Command("xcrun", args...))
		thinDylibs[i] = thinDylib
	}

	finalDylib := thinDylibs[0]
	if len(thinDylibs) > 1 {
		finalDylib = filepath.Join(work, "LibSwipt.dylib")
		run(exec.Command("xcrun", append([]string{"lipo", "-create"}, append(thinDylibs, "-output", finalDylib)...)...))
	}

	for _, symlink := range []string{"Headers", "Modules", "Resources", "LibSwipt"} {
		_ = os.Remove(filepath.Join(frameworkDir, symlink))
	}
	if err = os.Rename(filepath.Join(versionDir, "Headers"), filepath.Join(frameworkDir, "Headers")); err != nil {
		log.Fatal(err)
	}
	if err = os.Rename(filepath.Join(versionDir, "Modules"), filepath.Join(frameworkDir, "Modules")); err != nil {
		log.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Join(frameworkDir, "Versions")); err != nil {
		log.Fatal(err)
	}

	dylibBytes, err := os.ReadFile(finalDylib)
	if err != nil {
		log.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(frameworkDir, "LibSwipt"), dylibBytes, 0o755); err != nil {
		log.Fatal(err)
	}

	infoPlist := map[string]any{
		"CFBundleDevelopmentRegion":     "en",
		"CFBundleExecutable":            "LibSwipt",
		"CFBundleIdentifier":            "io.nekohasekai.swipt.LibSwipt",
		"CFBundleInfoDictionaryVersion": "6.0",
		"CFBundleName":                  "LibSwipt",
		"CFBundlePackageType":           "FMWK",
		"CFBundleShortVersionString":    "1.0",
		"CFBundleSupportedPlatforms":    []string{platform},
		"CFBundleVersion":               "1",
		"MinimumOSVersion":              iosVersion,
		"UIDeviceFamily":                []int{1, 2},
	}
	plistBytes, err := plist.MarshalIndent(infoPlist, plist.XMLFormat, "\t")
	if err != nil {
		log.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(frameworkDir, "Info.plist"), plistBytes, 0o644); err != nil {
		log.Fatal(err)
	}
}

func pathValue(environment []string) string {
	value := os.Getenv("PATH")
	for _, entry := range environment {
		if len(entry) >= 5 && entry[:5] == "PATH=" {
			value = entry[5:]
		}
	}
	return value
}

func pinnedGomobileVersion() string {
	info, loaded := debug.ReadBuildInfo()
	if !loaded {
		log.Fatal("missing build info")
	}
	module := common.Find(info.Deps, func(module *debug.Module) bool {
		return module.Path == gomobileModule
	})
	if module == nil {
		log.Fatal("missing ", gomobileModule, " in build info")
	}
	return module.Version
}

func toolInstalled(path string, packagePath string, version string) bool {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return false
	}
	return info.Path == packagePath && info.Main.Path == gomobileModule && info.Main.Version == version
}

func run(command *exec.Cmd) {
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	err := command.Run()
	if err != nil {
		log.Fatal(err)
	}
}
