package toolchain

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// The definitions Bun builds mimalloc with, apart from those that make it
// replace malloc (oven-sh/bun v1.4.4, scripts/build/deps/mimalloc.ts:30-125).
var mimallocFlags = []string{
	"-DMI_CMAKE_BUILD_TYPE=release", "-DMI_STATIC_LIB", "-DMI_SKIP_COLLECT_ON_EXIT=1", "-DMI_NO_PROCESS_DETACH=1",
	"-DMI_FREE_USE_PAGEMAP=1", "-DMI_BUILD_RELEASE",
}

var zstdFlags = []string{"-DZSTD_DISABLE_ASM=1"}

var sqliteFlags = []string{
	"-DSQLITE_ENABLE_COLUMN_METADATA", "-DSQLITE_ENABLE_DBSTAT_VTAB", "-DSQLITE_ENABLE_FTS3", "-DSQLITE_ENABLE_FTS3_PARENTHESIS",
	"-DSQLITE_ENABLE_FTS4", "-DSQLITE_ENABLE_FTS5", "-DSQLITE_ENABLE_MATH_FUNCTIONS", "-DSQLITE_ENABLE_PREUPDATE_HOOK",
	"-DSQLITE_ENABLE_RTREE", "-DSQLITE_ENABLE_SESSION", "-DSQLITE_OMIT_LOAD_EXTENSION",
}

type sources struct {
	mimalloc string
	zstd     string
	sqlite   string
}

func nativeSources(buildDirectory string) sources {
	deps := filepath.Join(buildDirectory, "deps")
	var (
		result sources
		group  sync.WaitGroup
	)
	group.Go(func() { result.mimalloc = unpack(buildDirectory, mimalloc, filepath.Join(deps, "mimalloc"), 1) })
	group.Go(func() { result.zstd = unpack(buildDirectory, zstd, filepath.Join(deps, "zstd"), 1) })
	group.Go(func() { result.sqlite = unpack(buildDirectory, sqlite, filepath.Join(deps, "sqlite"), 1) })
	group.Wait()
	return result
}

func (s sources) zstdFiles() []string {
	var files []string
	for _, directory := range []string{"lib/common", "lib/decompress"} {
		matched, err := filepath.Glob(filepath.Join(s.zstd, directory, "*.c"))
		if err != nil {
			log.Fatal(err)
		}
		files = append(files, matched...)
	}
	return files
}

const llvmVersion = "23"

func llvmEnvironment() []string {
	var directories []string
	for _, prefix := range []string{os.Getenv("LLVM_PREFIX"), "/opt/homebrew/opt/llvm@" + llvmVersion, "/opt/homebrew/opt/lld@" + llvmVersion, "/usr/local/opt/llvm@" + llvmVersion, "/usr/local/opt/lld@" + llvmVersion, "/usr/lib/llvm-" + llvmVersion} {
		if prefix == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(prefix, "bin")); err == nil {
			directories = append(directories, filepath.Join(prefix, "bin"))
		}
	}
	if len(directories) == 0 {
		log.Fatal("LLVM ", llvmVersion, " is missing; install llvm@", llvmVersion, " and lld@", llvmVersion)
	}
	return []string{"PATH=" + strings.Join(append(directories, os.Getenv("PATH")), string(os.PathListSeparator))}
}

var compileSlots = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))

func buildArchive(environment []string, library string, compiler string, directory string, flags []string, files ...string) {
	objects, err := os.MkdirTemp(directory, "objects-")
	if err != nil {
		log.Fatal(err)
	}
	compilerPath := lookPath(environment, compiler)
	commandEnv := append(os.Environ(), environment...)
	var group sync.WaitGroup
	for _, file := range files {
		group.Go(func() {
			compileSlots <- struct{}{}
			defer func() { <-compileSlots }()
			command := exec.Command(compilerPath, append(slices.Clone(flags), file)...)
			command.Dir = objects
			command.Env = commandEnv
			run(command)
		})
	}
	group.Wait()
	matched, err := filepath.Glob(filepath.Join(objects, "*"))
	if err != nil {
		log.Fatal(err)
	}
	slices.Sort(matched)
	if err := os.Remove(library); err != nil && !os.IsNotExist(err) {
		log.Fatal(err)
	}
	command := exec.Command(lookPath(environment, "llvm-ar"), append([]string{"rcs", library}, matched...)...)
	command.Env = commandEnv
	run(command)
	if err := os.RemoveAll(objects); err != nil {
		log.Fatal(err)
	}
}

func lookPath(environment []string, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	for _, variable := range environment {
		value, found := strings.CutPrefix(variable, "PATH=")
		if !found {
			continue
		}
		for _, directory := range filepath.SplitList(value) {
			file := filepath.Join(directory, name)
			if info, err := os.Stat(file); err == nil && !info.IsDir() {
				return file
			}
		}
	}
	log.Fatal(name, " is missing; install llvm@", llvmVersion, " and lld@", llvmVersion)
	return ""
}
