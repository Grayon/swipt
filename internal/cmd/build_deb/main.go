package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"

	"howett.net/plist"
)

const (
	appPath          = "build/Payload/Swipt.app"
	entitlementsPath = "Swipt/Jailbreak.entitlements"
	metadataPath     = "build/metadata.json"
	maintainer       = "nekohasekai <i@sekai.icu>"
)

type debTarget struct {
	architecture  string
	installPrefix string
	rootfsPrefix  string
}

var debTargets = []debTarget{
	{architecture: "iphoneos-arm64", installPrefix: "/var/jb"},
	{architecture: "iphoneos-arm64e", rootfsPrefix: "/rootfs"},
}

type metadata struct {
	Version  string       `json:"version"`
	Build    int          `json:"build"`
	Packages []debPackage `json:"packages"`
}

type debPackage struct {
	Asset   string `json:"asset"`
	Control string `json:"control"`
	Size    int64  `json:"size"`
	MD5     string `json:"md5"`
	SHA1    string `json:"sha1"`
	SHA256  string `json:"sha256"`
	SHA512  string `json:"sha512"`
}

func main() {
	err := buildDebs()
	if err != nil {
		log.Fatal(err)
	}
}

func buildDebs() error {
	tempDir, err := os.MkdirTemp("", "swipt-deb-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tempDir)
	app := filepath.Join(tempDir, "Swipt.app")
	err = os.CopyFS(app, os.DirFS(appPath))
	if err != nil {
		return E.Cause(err, "copy ", appPath)
	}
	err = os.RemoveAll(filepath.Join(app, "DeveloperDiskImage"))
	if err != nil {
		return E.Cause(err, "remove DeveloperDiskImage")
	}
	infoPath := filepath.Join(app, "Info.plist")
	content, err := os.ReadFile(infoPath)
	if err != nil {
		return err
	}
	var info map[string]any
	_, err = plist.Unmarshal(content, &info)
	if err != nil {
		return E.Cause(err, "read Info.plist")
	}
	// Notification authorization does not persist for the jailbreak app without
	// SBAppUsesLocalNotifications.
	info["SBAppUsesLocalNotifications"] = true
	content, err = plist.Marshal(info, plist.BinaryFormat)
	if err != nil {
		return err
	}
	err = os.WriteFile(infoPath, content, 0o644)
	if err != nil {
		return err
	}
	err = codesignApp(app)
	if err != nil {
		return err
	}
	shortVersion := info["CFBundleShortVersionString"].(string)
	bundleVersion := info["CFBundleVersion"].(string)
	build, err := strconv.Atoi(bundleVersion)
	if err != nil {
		return E.Cause(err, "parse CFBundleVersion")
	}
	version := shortVersion
	if info["SwiptChannel"] != "stable" {
		version += "~nightly." + bundleVersion
	}
	result := metadata{Version: shortVersion, Build: build}
	modTime := time.Now().UTC().Truncate(time.Second)
	for _, target := range debTargets {
		asset := "Swipt-" + target.architecture + ".deb"
		var pkg debPackage
		pkg, err = writeDeb(app, info, version, target, modTime, filepath.Join("build", asset))
		if err != nil {
			return E.Cause(err, "write ", asset)
		}
		result.Packages = append(result.Packages, pkg)
	}
	output, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(metadataPath, append(output, '\n'), 0o644)
}

func codesignApp(app string) error {
	frameworksDir := filepath.Join(app, "Frameworks")
	frameworks, err := os.ReadDir(frameworksDir)
	if err != nil {
		return err
	}
	for _, framework := range frameworks {
		err = codesign(filepath.Join(frameworksDir, framework.Name()))
		if err != nil {
			return err
		}
	}
	return codesign("--entitlements", entitlementsPath, app)
}

func codesign(args ...string) error {
	command := exec.Command("/usr/bin/codesign", append([]string{"--force", "--sign", "-", "--timestamp=none"}, args...)...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	err := command.Run()
	if err != nil {
		return E.Cause(err, "codesign ", args[len(args)-1])
	}
	return nil
}

func writeDeb(app string, info map[string]any, version string, target debTarget, modTime time.Time, outputPath string) (debPackage, error) {
	bundleID := info["CFBundleIdentifier"].(string)
	installedApp := target.installPrefix + "/Applications/" + filepath.Base(app)
	var data bytes.Buffer
	installedSize, err := writeDataTarGz(&data, app, installedApp, modTime)
	if err != nil {
		return debPackage{}, err
	}
	control := fmt.Sprintf(`Package: %s
Name: %s
Version: %s
Architecture: %s
Maintainer: %s
Author: %s
Section: Utilities
Priority: optional
Depends: firmware (>= %s), uikittools
Installed-Size: %d
Homepage: https://swipt.io
Description: The universal automation platform for iOS and Android.
 Swipt automates this iPhone or iPad with JavaScript Swiplets.
`,
		strings.ToLower(bundleID),
		info["CFBundleDisplayName"].(string),
		version,
		target.architecture,
		maintainer,
		maintainer,
		info["MinimumOSVersion"].(string),
		(installedSize+1023)/1024,
	)
	uicache := fmt.Sprintf(`UICACHE=$(command -v uicache || echo %s/usr/bin/uicache)`, target.installPrefix)
	// Dopamine refuses to jailbreak while an app in /var/containers/Bundle/Application has the
	// CFBundleIdentifier of an app in the jailbreak's /Applications, reading each Info.plist from disk
	// (Dopamine 5b1d2c1, Application/Dopamine/Jailbreak/DOJailbreaker.m:466-505). AltStore and
	// SideStore install under a suffixed CFBundleIdentifier and keep the original one as
	// ALTBundleIdentifier in Info.plist; MobileContainerManager records the installed identifier as
	// MCMMetadataIdentifier in the container's binary .com.apple.mobile_container_manager.metadata.plist.
	postinst := fmt.Sprintf(`#!/bin/sh
if [ "$1" = configure ]; then
	%[1]s
	for app in %[2]s/private/var/containers/Bundle/Application/*/*.app; do
		if LC_ALL=C grep -qsF "$(printf '%[3]s')%[4]s" "${app%%/*}/.com.apple.mobile_container_manager.metadata.plist"; then
			"$UICACHE" -u "$app" >/dev/null 2>&1 || true
			rm -rf "${app%%/*}"
		fi
	done
	"$UICACHE" -p %[5]s
fi
exit 0
`, uicache, target.rootfsPrefix, binaryPlistStringMarker(len(bundleID)), bundleID, installedApp)
	prerm := fmt.Sprintf(`#!/bin/sh
if [ "$1" = remove ] || [ "$1" = deconfigure ]; then
	%s
	"$UICACHE" -u %s
fi
exit 0
`, uicache, installedApp)
	var controlArchive bytes.Buffer
	err = writeControlTarGz(&controlArchive, modTime, []controlFile{
		{name: "control", mode: 0o644, content: control},
		{name: "postinst", mode: 0o755, content: postinst},
		{name: "prerm", mode: 0o755, content: prerm},
	})
	if err != nil {
		return debPackage{}, err
	}
	var deb bytes.Buffer
	deb.WriteString("!<arch>\n")
	writeArMember(&deb, "debian-binary", modTime, []byte("2.0\n"))
	writeArMember(&deb, "control.tar.gz", modTime, controlArchive.Bytes())
	writeArMember(&deb, "data.tar.gz", modTime, data.Bytes())
	content := deb.Bytes()
	err = os.WriteFile(outputPath, content, 0o644)
	if err != nil {
		return debPackage{}, err
	}
	md5Sum := md5.Sum(content)
	sha1Sum := sha1.Sum(content)
	sha256Sum := sha256.Sum256(content)
	sha512Sum := sha512.Sum512(content)
	return debPackage{
		Asset:   filepath.Base(outputPath),
		Control: strings.TrimSpace(control),
		Size:    int64(len(content)),
		MD5:     hex.EncodeToString(md5Sum[:]),
		SHA1:    hex.EncodeToString(sha1Sum[:]),
		SHA256:  hex.EncodeToString(sha256Sum[:]),
		SHA512:  hex.EncodeToString(sha512Sum[:]),
	}, nil
}

func binaryPlistStringMarker(length int) string {
	if length < 15 {
		return fmt.Sprintf(`\%03o`, 0x50|length)
	}
	return fmt.Sprintf(`_\020\%03o`, length)
}

func writeDataTarGz(output io.Writer, app, installedApp string, modTime time.Time) (int64, error) {
	gzipWriter, err := gzip.NewWriterLevel(output, gzip.BestCompression)
	if err != nil {
		return 0, err
	}
	tarWriter := tar.NewWriter(gzipWriter)
	directories := []string{"./"}
	for segment := range strings.SplitSeq(strings.Trim(filepath.Dir(installedApp), "/"), "/") {
		directories = append(directories, directories[len(directories)-1]+segment+"/")
	}
	for _, directory := range directories {
		err = tarWriter.WriteHeader(tarHeader(tar.TypeDir, directory, 0o755, modTime))
		if err != nil {
			return 0, err
		}
	}
	var installedSize int64
	err = filepath.WalkDir(app, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relativePath, err := filepath.Rel(app, path)
		if err != nil {
			return err
		}
		name := "." + installedApp
		if relativePath != "." {
			name += "/" + filepath.ToSlash(relativePath)
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		mode := fileInfo.Mode()
		switch {
		case mode.IsDir():
			return tarWriter.WriteHeader(tarHeader(tar.TypeDir, name+"/", 0o755, modTime))
		case mode&fs.ModeSymlink != 0:
			header := tarHeader(tar.TypeSymlink, name, 0o755, modTime)
			header.Linkname, err = os.Readlink(path)
			if err != nil {
				return err
			}
			return tarWriter.WriteHeader(header)
		}
		header := tarHeader(tar.TypeReg, name, 0o644, modTime)
		if mode&0o111 != 0 {
			header.Mode = 0o755
		}
		header.Size = fileInfo.Size()
		installedSize += header.Size
		err = tarWriter.WriteHeader(header)
		if err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(tarWriter, file)
		return err
	})
	if err != nil {
		return 0, err
	}
	err = tarWriter.Close()
	if err != nil {
		return 0, err
	}
	return installedSize, gzipWriter.Close()
}

type controlFile struct {
	name    string
	mode    int64
	content string
}

func writeControlTarGz(output io.Writer, modTime time.Time, files []controlFile) error {
	gzipWriter, err := gzip.NewWriterLevel(output, gzip.BestCompression)
	if err != nil {
		return err
	}
	tarWriter := tar.NewWriter(gzipWriter)
	err = tarWriter.WriteHeader(tarHeader(tar.TypeDir, "./", 0o755, modTime))
	if err != nil {
		return err
	}
	for _, file := range files {
		header := tarHeader(tar.TypeReg, "./"+file.name, file.mode, modTime)
		header.Size = int64(len(file.content))
		err = tarWriter.WriteHeader(header)
		if err != nil {
			return err
		}
		_, err = io.WriteString(tarWriter, file.content)
		if err != nil {
			return err
		}
	}
	err = tarWriter.Close()
	if err != nil {
		return err
	}
	return gzipWriter.Close()
}

func tarHeader(typeFlag byte, name string, mode int64, modTime time.Time) *tar.Header {
	return &tar.Header{
		Typeflag: typeFlag,
		Name:     name,
		Mode:     mode,
		Uname:    "root",
		Gname:    "wheel",
		ModTime:  modTime,
		Format:   tar.FormatGNU,
	}
}

func writeArMember(output *bytes.Buffer, name string, modTime time.Time, body []byte) {
	fmt.Fprintf(output, "%-16s%-12d%-6d%-6d%-8s%-10d`\n", name, modTime.Unix(), 0, 0, "100644", len(body))
	output.Write(body)
	if len(body)%2 != 0 {
		output.WriteByte('\n')
	}
}
