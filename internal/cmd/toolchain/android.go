package toolchain

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var androidTriples = map[string]string{"arm64": "aarch64-linux-android"}

const (
	androidJSCName          = "libswipt-jsc.so"
	androidJSCVersionScript = "{\n\tglobal:\n\t\tJS*;\n\t\tkJS*;\n\t\tjsc_*;\n\tlocal:\n\t\t*;\n};\n"
)

// The NDK that Bun's WebKit is built for Android with, and the NDK's runtimes
// that the host clang is given in place of its own (oven-sh/WebKit d6375c72,
// Dockerfile.android:6-8, 64-77). The API level is the minimum SDK of the app,
// android/app/build.gradle.kts.
var (
	androidNDK      = pin("https://dl.google.com/android/repository/android-ndk-r27c-linux.zip", "59c2f6dc96743b5daf5d1626684640b20a6bd2b1d85b13156b90333741bad5cc")
	androidAPILevel = 34
)

func androidEnvironment(buildDirectory string, t Target) []string {
	env, jscDir := androidToolchain(buildDirectory, t)
	for i, v := range env {
		if after, ok := strings.CutPrefix(v, "CGO_LDFLAGS="); ok {
			env[i] = "CGO_LDFLAGS=" + after + " -L" + jscDir
		}
	}
	return env
}

func AndroidJSC(buildDirectory string, t Target) string {
	_, jscDir := androidToolchain(buildDirectory, t)
	return filepath.Join(jscDir, androidJSCName)
}

func androidToolchain(buildDirectory string, t Target) ([]string, string) {
	environment := llvmEnvironment()
	sysroot, resourceDirectory := androidSysroot(buildDirectory, environment, t)
	targetFlags := []string{"--target=" + androidTriples[t.Arch] + strconv.Itoa(androidAPILevel), "--sysroot=" + sysroot, "-resource-dir=" + resourceDirectory}
	crossEnv, webKitDirectory, native := crossEnvironment(buildDirectory, environment, t, false, targetFlags...)
	jscDir := buildAndroidJSC(buildDirectory, environment, t, webKitDirectory, native, targetFlags)
	return crossEnv, jscDir
}

func buildAndroidJSC(buildDirectory string, environment []string, t Target, webKitDirectory string, native string, targetFlags []string) string {
	wrapperCpp := filepath.Join("internal", "jsc", "jsc_webkit.cpp")
	wrapperHeader := filepath.Join("internal", "jsc", "jsc_thread.h")
	linkLibs := []string{
		"-lJavaScriptCore", "-lWTF", "-lbmalloc", "-lmimalloc",
		"-licui18n", "-licuuc", "-licudata", "-static-libstdc++",
		"-llog", "-lm", "-ldl",
	}
	keyInputs := slices.Concat([]string{webKit[t].sha256, mimalloc.sha256, fileDigest(wrapperCpp), fileDigest(wrapperHeader), androidJSCVersionScript}, linkLibs)
	for _, flag := range targetFlags {
		keyInputs = append(keyInputs, strings.ReplaceAll(flag, buildDirectory, ""))
	}
	return prepare(filepath.Join(buildDirectory, "jsc", t.String()), digest(keyInputs...), func(partial string) {
		jscArchive := filepath.Join(webKitDirectory, "lib", "libJavaScriptCore.a")
		arPath := lookPath(environment, "llvm-ar")
		commandEnv := append(os.Environ(), environment...)

		listCmd := exec.Command(arPath, "t", jscArchive)
		listCmd.Env = commandEnv
		membersOut, err := listCmd.Output()
		if err != nil {
			log.Fatal("llvm-ar t ", jscArchive, ": ", err)
		}
		var apiMembers []string
		for member := range strings.SplitSeq(string(membersOut), "\n") {
			member = strings.TrimSpace(member)
			if strings.HasPrefix(member, "UnifiedSource-API-") && strings.HasSuffix(member, ".o") {
				apiMembers = append(apiMembers, member)
			}
		}
		slices.Sort(apiMembers)
		if len(apiMembers) == 0 {
			log.Fatal(jscArchive, ": no UnifiedSource-API-*.o members")
		}
		extractCmd := exec.Command(arPath, append([]string{"x", jscArchive}, apiMembers...)...)
		extractCmd.Dir = partial
		extractCmd.Env = commandEnv
		run(extractCmd)

		clangxx := lookPath(environment, "clang++")
		wrapperObj := filepath.Join(partial, "jsc_webkit.o")
		compileArgs := slices.Concat(targetFlags, []string{
			"-c", "-O2", "-fPIC", "-ffunction-sections", "-fdata-sections",
			"-std=c++23", "-fno-exceptions", "-fno-rtti", "-DNDEBUG",
			"-DJS_NO_EXPORT",
			"-DSTATICALLY_LINKED_WITH_JavaScriptCore=1",
			"-DBUILDING_WITH_CMAKE=1",
			"-DJSC_OBJC_API_ENABLED=0",
			"-DBUILDING_JSCONLY__",
			"-DUSE_BUN_MIMALLOC=1",
			"-Iinternal/jsc",
			"-I" + filepath.Join(webKitDirectory, "include"),
			"-I" + filepath.Join(webKitDirectory, "include", "JavaScriptCore"),
			"-o", wrapperObj,
			wrapperCpp,
		})
		compileCmd := exec.Command(clangxx, compileArgs...)
		compileCmd.Env = commandEnv
		run(compileCmd)

		versionScript := filepath.Join(partial, "jsc.lds")
		if err = os.WriteFile(versionScript, []byte(androidJSCVersionScript), 0o600); err != nil {
			log.Fatal(err)
		}

		apiObjects := make([]string, len(apiMembers))
		for i, m := range apiMembers {
			apiObjects[i] = filepath.Join(partial, m)
		}
		outputSo := filepath.Join(partial, androidJSCName)
		linkArgs := slices.Concat(
			targetFlags,
			[]string{
				"--rtlib=compiler-rt", "--unwindlib=libunwind",
				"-shared", "-fuse-ld=lld", "-s",
				"-Wl,--no-undefined",
				"-Wl,--build-id=none",
				"-Wl,-soname," + androidJSCName,
				"-Wl,-Bsymbolic",
				"-Wl,--gc-sections",
				"-Wl,-z,max-page-size=16384",
				"-Wl,--version-script=" + versionScript,
				"-o", outputSo,
				wrapperObj,
			},
			apiObjects,
			append([]string{
				"-L" + filepath.Join(webKitDirectory, "lib"),
				"-L" + native,
			}, linkLibs...),
		)
		linkCmd := exec.Command(clangxx, linkArgs...)
		linkCmd.Env = commandEnv
		run(linkCmd)

		_ = os.Remove(wrapperObj)
		_ = os.Remove(versionScript)
		for _, obj := range apiObjects {
			_ = os.Remove(obj)
		}
	})
}

func fileDigest(file string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		log.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func androidSysroot(buildDirectory string, environment []string, t Target) (sysroot string, resourceDirectory string) {
	output, err := exec.Command(lookPath(environment, "clang"), "-print-resource-dir").Output()
	if err != nil {
		log.Fatal("clang -print-resource-dir: ", err)
	}
	hostResourceDirectory := strings.TrimSpace(string(output))
	runtimeArch, _, _ := strings.Cut(androidTriples[t.Arch], "-")
	prebuilt := strings.TrimSuffix(path.Base(androidNDK.url), "-linux.zip") + "/toolchains/llvm/prebuilt/linux-x86_64/"
	runtimes := map[string]string{
		"libclang_rt.builtins-" + runtimeArch + "-android.a": "libclang_rt.builtins.a",
		runtimeArch + "/libunwind.a":                         "libunwind.a",
	}
	prepared := prepare(filepath.Join(buildDirectory, "sysroot", t.String()), digest(androidNDK.sha256, t.Arch, strconv.Itoa(androidAPILevel), hostResourceDirectory), func(partial string) {
		reader, err := zip.OpenReader(fetch(buildDirectory, androidNDK))
		if err != nil {
			log.Fatal(err)
		}
		defer reader.Close()
		runtimeDirectory := filepath.Join(partial, "clang", "lib", runtimeArch+"-unknown-linux-android"+strconv.Itoa(androidAPILevel))
		for _, entry := range reader.File {
			name, found := strings.CutPrefix(entry.Name, prebuilt)
			if !found {
				continue
			}
			if member, found := strings.CutPrefix(name, "sysroot/"); found {
				extract(entry, filepath.Join(partial, "sysroot", filepath.FromSlash(member)))
				continue
			}
			if _, runtime, found := strings.Cut(name, "/lib/linux/"); found && strings.HasPrefix(name, "lib/clang/") && runtimes[runtime] != "" {
				extract(entry, filepath.Join(runtimeDirectory, runtimes[runtime]))
			}
		}
		if err = os.Symlink(filepath.Join(hostResourceDirectory, "include"), filepath.Join(partial, "clang", "include")); err != nil {
			log.Fatal(err)
		}
	})
	return filepath.Join(prepared, "sysroot"), filepath.Join(prepared, "clang")
}
