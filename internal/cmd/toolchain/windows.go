package toolchain

import (
	"log"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

type msvcArchitecture struct {
	library string
	triple  string
	xwin    string
}

var msvcArchitectures = map[string]msvcArchitecture{
	"amd64": {"x64", "x86_64-pc-windows-msvc", "x86_64"},
	"arm64": {"arm64", "aarch64-pc-windows-msvc", "aarch64"},
}

// The versions of the Windows SDK and the MSVC CRT that Bun's WebKit is built
// with (oven-sh/WebKit d6375c72, Dockerfile.windows:43-44), and the serviced
// UCRT that Bun lays over the one these bring, which formats numbers wrong on
// ARM64 (oven-sh/bun v1.4.4, scripts/build/winsysroot.ts:47-62).
var (
	windowsSDKVersion = "10.0.26100"
	msvcCRTVersion    = "14.44.17.14"
	ucrt              = map[string]download{
		"amd64": pin("https://api.nuget.org/v3-flatcontainer/microsoft.windows.sdk.cpp.x64/10.0.26100.8249/microsoft.windows.sdk.cpp.x64.10.0.26100.8249.nupkg", "dba411916afdd47c99fecdf7d5558df7679d291dc338746590ae9adf5fd0511b"),
		"arm64": pin("https://api.nuget.org/v3-flatcontainer/microsoft.windows.sdk.cpp.arm64/10.0.26100.8249/microsoft.windows.sdk.cpp.arm64.10.0.26100.8249.nupkg", "bae2af84725fb943385712a8a3e160d25be4ef0fdf7e5cccbd56c1daed7e36bf"),
	}
)

var (
	visualStudioManifest = pin("https://download.visualstudio.microsoft.com/download/pr/6bd63d7f-1818-4e03-a552-9feb11496c19/8d9e516e27b5de40b0b3c5f042ea975a63c1744999a72125df4fbfc136b4ae9d/VisualStudio.17.Release.chman", "b300b5af6b2056b64861c3bb0329fe3356e24cd2c4b45e9d78a9a7ec123b1ed6")
	xwinLinux            = map[string]download{
		"amd64": pin("https://github.com/Jake-Shadle/xwin/releases/download/0.10.0/xwin-0.10.0-x86_64-unknown-linux-musl.tar.gz", "d870eb4b2f390878af6da1ccd3cf321d22fcb72720984853b4be732ae597fc88"),
		"arm64": pin("https://github.com/Jake-Shadle/xwin/releases/download/0.10.0/xwin-0.10.0-aarch64-unknown-linux-musl.tar.gz", "6d56d28537a86f37aa3d041318898f25ee3100c6b6ec332ad873c28faf37be23"),
	}
)

// The go command before Go 1.27 passes -mthreads to the C compiler for windows,
// which clang rejects for an -msvc target (go1.26.8,
// src/cmd/go/internal/work/exec.go:2453).
const windowsToolchain = "go1.27.1"

func windowsEnvironment(buildDirectory string, t Target) []string {
	architecture := msvcArchitectures[t.Arch]
	var (
		sysroot         string
		webKitDirectory string
		sources         sources
		ucrtDirectory   string
		group           sync.WaitGroup
	)
	group.Go(func() {
		sysroot = windowsSysroot(buildDirectory, architecture)
	})
	group.Go(func() {
		webKitDirectory = unpack(buildDirectory, webKit[t], filepath.Join(buildDirectory, "webkit", t.String()), 1, "bun-webkit/bin")
	})
	group.Go(func() {
		sources = nativeSources(buildDirectory)
	})
	group.Go(func() {
		ucrtDirectory = filepath.Join(unpack(buildDirectory, ucrt[t.Arch], filepath.Join(buildDirectory, "deps", "ucrt-"+t.Arch), 1), "ucrt", architecture.library)
	})
	group.Wait()
	environment := llvmEnvironment()
	compiler := []string{"/c", "/O2", "/MT", "-DNDEBUG", "--target=" + architecture.triple, "/winsysroot", sysroot, "-w"}
	keyInputs := slices.Concat([]string{mimalloc.sha256, zstd.sha256, sqlite.sha256, architecture.triple, filepath.Base(sysroot)}, mimallocFlags, zstdFlags, sqliteFlags)
	native := prepare(filepath.Join(buildDirectory, "native", t.String()), digest(keyInputs...), func(partial string) {
		var libs sync.WaitGroup
		libs.Go(func() {
			buildArchive(environment, filepath.Join(partial, "mimalloc.lib"), "clang-cl", partial,
				slices.Concat(compiler, mimallocFlags, []string{"/TP", "-I" + filepath.Join(sources.mimalloc, "include"), "--"}),
				filepath.Join(sources.mimalloc, "src/static.c"))
		})
		libs.Go(func() {
			buildArchive(environment, filepath.Join(partial, "zstd.lib"), "clang-cl", partial,
				slices.Concat(compiler, zstdFlags, []string{"--"}),
				sources.zstdFiles()...)
		})
		libs.Go(func() {
			buildArchive(environment, filepath.Join(partial, "sqlite3.lib"), "clang-cl", partial,
				slices.Concat(compiler, sqliteFlags, []string{"--"}),
				filepath.Join(sources.sqlite, "sqlite3.c"))
		})
		libs.Wait()
	})
	msvc := filepath.Join(sysroot, "VC/Tools/MSVC", msvcCRTVersion)
	include := filepath.Join(sysroot, "Windows Kits/10/Include", windowsSDKVersion)
	library := filepath.Join(sysroot, "Windows Kits/10/Lib", windowsSDKVersion)
	clang := "clang --target=" + architecture.triple + " -fuse-ld=lld"
	return append(environment,
		"GOTOOLCHAIN="+windowsToolchain,
		"CC="+clang,
		"CXX="+strings.Replace(clang, "clang", "clang++", 1),
		"INCLUDE="+strings.Join([]string{filepath.Join(msvc, "include"), filepath.Join(include, "ucrt"), filepath.Join(include, "um"), filepath.Join(include, "shared"), filepath.Join(include, "winrt")}, ";"),
		"LIB="+strings.Join([]string{ucrtDirectory, filepath.Join(msvc, "lib", architecture.library), filepath.Join(library, "ucrt", architecture.library), filepath.Join(library, "um", architecture.library)}, ";"),
		"CGO_CFLAGS=-O2 -I"+filepath.Join(webKitDirectory, "include")+" -I"+filepath.Join(sources.zstd, "lib")+" -I"+sources.sqlite,
		"CGO_CXXFLAGS=-I"+filepath.Join(webKitDirectory, "include")+" -I"+filepath.Join(webKitDirectory, "include/JavaScriptCore"),
		"CGO_LDFLAGS=-L"+filepath.Join(webKitDirectory, "lib")+" -L"+native+" -Wl,-ignore:4099",
	)
}

func windowsSysroot(buildDirectory string, architecture msvcArchitecture) string {
	xwin, err := exec.LookPath("xwin")
	if err != nil {
		if runtime.GOOS != "linux" || xwinLinux[runtime.GOARCH].url == "" {
			log.Fatal("xwin: ", err)
		}
		xwin = filepath.Join(unpack(buildDirectory, xwinLinux[runtime.GOARCH], filepath.Join(buildDirectory, "deps", "xwin-"+runtime.GOARCH), 1), "xwin")
	}
	version, err := exec.Command(xwin, "--version").Output()
	if err != nil {
		log.Fatal("xwin: ", err)
	}
	key := digest(string(version), visualStudioManifest.sha256, architecture.xwin, windowsSDKVersion, msvcCRTVersion)
	return prepare(filepath.Join(buildDirectory, "winsysroot-"+architecture.xwin), key, func(partial string) {
		run(exec.Command(xwin,
			"--accept-license", "--manifest", fetch(buildDirectory, visualStudioManifest), "--arch", architecture.xwin, "--sdk-version", windowsSDKVersion, "--crt-version", msvcCRTVersion,
			"--cache-dir", filepath.Join(buildDirectory, "xwin-cache"), "splat", "--use-winsysroot-style", "--preserve-ms-arch-notation", "--output", partial,
		))
	})
}
