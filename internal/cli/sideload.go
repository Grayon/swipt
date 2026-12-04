package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	clidata "github.com/swipt-automation/swipt/cli"
	"github.com/swipt-automation/swipt/internal/proto"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ocsp"
	"howett.net/plist"
)

const (
	swiptRepository      = "swipt-automation/swipt"
	guestTeamID          = "SWIPTLOCAL"
	xcodeAccountsHint    = "Xcode › Settings › Accounts"
	xcodeProfilesSubpath = "Library/Developer/Xcode/UserData/Provisioning Profiles"
)

var (
	xcodeErrorLineRegex  = regexp.MustCompile(`^(xcodebuild: )?error: `)
	xcodeStepLineRegex   = regexp.MustCompile(`^[A-Z]\w* `)
	identityLineRegex    = regexp.MustCompile(`\) ([0-9A-F]{40}) "Apple Development: `)
	certBlockRegex       = regexp.MustCompile(`SHA-1 hash: ([0-9A-F]{40})[\s\S]*?(-----BEGIN CERTIFICATE-----[\s\S]*?-----END CERTIFICATE-----)`)
	cachedAppDirRegex    = regexp.MustCompile(`^Swipt-\d+$`)
	cachedCleanupRegex   = regexp.MustCompile(`^Swipt-\d+(\.ipa|\.download)?$`)
	diskImageEntryRegex  = regexp.MustCompile(`^Payload/[^/]+\.app/DeveloperDiskImage/(.+)$`)
	noAccountsRegex      = regexp.MustCompile(`No Accounts?\b`)
	certFailedRegex      = regexp.MustCompile(`(?i)signing certificate|certificateType`)
	xcodeSelectRegex     = regexp.MustCompile(`requires Xcode|xcode-select`)
	deviceLockedMsgRegex = regexp.MustCompile(`\bdevice is locked\b`)
)

type targetDevice struct {
	platform string
	ios      iosDevice
	android  androidDevice
}

func (d targetDevice) name() string {
	if d.platform == "android" {
		return d.android.name
	}
	return d.ios.Name
}

func (d targetDevice) virtual() bool {
	if d.platform == "android" {
		return d.android.virtual
	}
	return d.ios.Virtual
}

func (d targetDevice) key() string {
	if d.platform == "android" {
		return "android:" + d.android.id
	}
	return "ios:" + d.ios.UDID
}

func (d targetDevice) identifier() string {
	if d.platform == "android" {
		return d.android.serial
	}
	return d.ios.UDID
}

func (d targetDevice) matchesIdentifier(given string) bool {
	if d.platform == "android" {
		return sameName(d.android.serial, given) || sameName(d.android.id, given)
	}
	return sameName(d.ios.UDID, given)
}

type githubAsset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type resolvedRelease struct {
	tag     string
	version string
	build   int
	asset   githubAsset
}

type githubHTTPError struct {
	status  int
	message string
}

func (e *githubHTTPError) Error() string {
	return e.message
}

type signingPeriodInfo struct {
	creation   time.Time
	expiration time.Time
}

func (p signingPeriodInfo) expiresSoon() bool {
	if p.expiration.IsZero() {
		return true
	}
	return time.Until(p.expiration) < p.expiration.Sub(p.creation)/2
}

type xcodeTeam struct {
	id   string
	name string
}

type iosSigning struct {
	identity     string
	entitlements string
	profile      string
}

// installd on a vphone guest accepts an ad hoc signature and needs
// application-identifier (vphone-cli 8c3630c7,
// VPhoneGuestComponents/MISFix/MISFixInstallPolicy.c).
func guestEntitlementsXML(id string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>application-identifier</key>
	<string>%[1]s.%[2]s</string>
	<key>com.apple.developer.team-identifier</key>
	<string>%[1]s</string>
	<key>com.apple.security.application-groups</key>
	<array>
		<string>%[1]s.%[2]s</string>
	</array>
	<key>get-task-allow</key>
	<true/>
	<key>keychain-access-groups</key>
	<array>
		<string>%[1]s.%[2]s</string>
	</array>
</dict>
</plist>
`, guestTeamID, id)
}

func stubPbxproj(id string, team string) string {
	return fmt.Sprintf(`// !$*UTF8*$!
{
	archiveVersion = 1;
	classes = {
	};
	objectVersion = 56;
	objects = {
		A1 = {isa = PBXFileReference; lastKnownFileType = sourcecode.c.c; path = main.c; sourceTree = "<group>"; };
		A2 = {isa = PBXFileReference; explicitFileType = wrapper.application; includeInIndex = 0; path = Stub.app; sourceTree = BUILT_PRODUCTS_DIR; };
		A3 = {isa = PBXBuildFile; fileRef = A1; };
		B1 = {isa = PBXGroup; children = (B2, B3); sourceTree = "<group>"; };
		B2 = {isa = PBXGroup; children = (A1); path = Stub; sourceTree = "<group>"; };
		B3 = {isa = PBXGroup; children = (A2); name = Products; sourceTree = "<group>"; };
		C1 = {isa = PBXSourcesBuildPhase; buildActionMask = 2147483647; files = (A3); runOnlyForDeploymentPostprocessing = 0; };
		D1 = {
			isa = PBXNativeTarget;
			buildConfigurationList = E1;
			buildPhases = (C1);
			buildRules = ();
			dependencies = ();
			name = Stub;
			productName = Stub;
			productReference = A2;
			productType = "com.apple.product-type.application";
		};
		E1 = {isa = XCConfigurationList; buildConfigurations = (F1); defaultConfigurationIsVisible = 0; defaultConfigurationName = Release; };
		E2 = {isa = XCConfigurationList; buildConfigurations = (F2); defaultConfigurationIsVisible = 0; defaultConfigurationName = Release; };
		F1 = {
			isa = XCBuildConfiguration;
			buildSettings = {
				CODE_SIGN_STYLE = Automatic;
				DEVELOPMENT_TEAM = "%s";
				GENERATE_INFOPLIST_FILE = YES;
				IPHONEOS_DEPLOYMENT_TARGET = 16.4;
				PRODUCT_BUNDLE_IDENTIFIER = "%s";
				PRODUCT_NAME = Stub;
				SDKROOT = iphoneos;
				TARGETED_DEVICE_FAMILY = "1,2";
			};
			name = Release;
		};
		F2 = {isa = XCBuildConfiguration; buildSettings = {}; name = Release; };
		G1 = {
			isa = PBXProject;
			buildConfigurationList = E2;
			compatibilityVersion = "Xcode 14.0";
			mainGroup = B1;
			productRefGroup = B3;
			projectDirPath = "";
			projectRoot = "";
			targets = (D1);
		};
	};
	rootObject = G1;
}
`, team, id)
}

func sideloadDownloadsDir() string {
	return filepath.Join(cacheDirectory(), "sideload")
}

func githubRequest(ctx context.Context, reqURL string, accept string, byteRange string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "swipt-cli")
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	resp, err := sharedHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		msg := fmt.Sprintf("GitHub answered %d for %s", resp.StatusCode, reqURL)
		if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 {
			if os.Getenv("GITHUB_TOKEN") != "" {
				msg += "; GITHUB_TOKEN must read the repository and stay under the rate limit"
			} else {
				msg += "; set GITHUB_TOKEN to a token that must read the repository and stay under the rate limit"
			}
		}
		return nil, &githubHTTPError{status: resp.StatusCode, message: msg}
	}
	return resp, nil
}

func findSwiptRelease(ctx context.Context, nightly bool, platform string) (resolvedRelease, error) {
	readRel := func(name string) (githubRelease, error) {
		resp, err := githubRequest(ctx, "https://api.github.com/repos/"+swiptRepository+"/releases/"+name, "application/vnd.github+json", "")
		if err != nil {
			return githubRelease{}, err
		}
		defer resp.Body.Close()
		var rel githubRelease
		if err = json.NewDecoder(resp.Body).Decode(&rel); err != nil {
			return githubRelease{}, err
		}
		return rel, nil
	}
	var release githubRelease
	var err error
	if nightly {
		release, err = readRel("tags/nightly")
	} else {
		release, err = readRel("latest")
		var ghErr *githubHTTPError
		if errors.As(err, &ghErr) && ghErr.status == 404 {
			release, err = readRel("tags/nightly")
		}
	}
	if err != nil {
		return resolvedRelease{}, err
	}
	findAsset := func(name string) (githubAsset, error) {
		for _, a := range release.Assets {
			if a.Name == name {
				return a, nil
			}
		}
		return githubAsset{}, E.New("release ", release.TagName, " has no ", name)
	}
	metaAsset, err := findAsset("metadata.json")
	if err != nil {
		return resolvedRelease{}, err
	}
	metaResp, err := githubRequest(ctx, metaAsset.URL, "application/octet-stream", "")
	if err != nil {
		return resolvedRelease{}, err
	}
	defer metaResp.Body.Close()
	var meta struct {
		Version string `json:"version"`
		Build   int    `json:"build"`
	}
	if err = json.NewDecoder(metaResp.Body).Decode(&meta); err != nil {
		return resolvedRelease{}, err
	}
	assetName := "Swipt.ipa"
	if platform == "android" {
		assetName = "Swipt.apk"
	}
	mainAsset, err := findAsset(assetName)
	if err != nil {
		return resolvedRelease{}, err
	}
	return resolvedRelease{
		tag:     release.TagName,
		version: meta.Version,
		build:   meta.Build,
		asset:   mainAsset,
	}, nil
}

func progressText(received int64, total int64) string {
	mb := func(b int64) string {
		return fmt.Sprintf("%.1f", float64(b)/1_000_000)
	}
	if total > 0 {
		pct := int(float64(received) / float64(total) * 100)
		return fmt.Sprintf("%s / %s MB  %d%%", mb(received), mb(total), pct)
	}
	return mb(received) + " MB"
}

func downloadGitHubFile(ctx context.Context, assetURL string, dstFile string, update func(string)) error {
	resp, err := githubRequest(ctx, assetURL, "application/octet-stream", "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	total, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	out, err := os.Create(dstFile)
	if err != nil {
		return err
	}
	defer out.Close()
	buf := make([]byte, 64*1024)
	var received int64
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
			received += int64(n)
			update(progressText(received, total))
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return out.Close()
}

func downloadGitHubRange(ctx context.Context, assetURL string, start int64, end int64, received func(int)) ([]byte, error) {
	resp, err := githubRequest(ctx, assetURL, "application/octet-stream", fmt.Sprintf("bytes=%d-%d", start, end-1))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, E.New("GitHub answered ", strconv.Itoa(resp.StatusCode), " to a range request for ", assetURL)
	}
	expected := int(end - start)
	data := make([]byte, expected)
	length := 0
	buf := make([]byte, 64*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if length+n > expected {
				return nil, E.New("GitHub answered more than ", strconv.Itoa(expected), " bytes for ", assetURL)
			}
			copy(data[length:], buf[:n])
			length += n
			received(n)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	if length != expected {
		return nil, E.New("GitHub answered ", strconv.Itoa(length), " of ", strconv.Itoa(expected), " bytes for ", assetURL)
	}
	return data, nil
}

func copyDirRecursive(src string, dst string) error {
	if runtime.GOOS == "darwin" {
		if exec.Command("cp", "-cR", src, dst).Run() == nil {
			return nil
		}
		_ = os.RemoveAll(dst)
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, lErr := os.Readlink(p)
			if lErr != nil {
				return lErr
			}
			return os.Symlink(link, target)
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		data, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func unpackCachedIPA(cached string, directory string) (string, error) {
	payload := filepath.Join(directory, "Payload")
	if err := copyDirRecursive(filepath.Join(cached, "Payload"), payload); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(payload)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".app") {
			return filepath.Join(payload, entry.Name()), nil
		}
	}
	return "", E.New("the IPA has no app in Payload")
}

func explainXcodeOutput(output string, team string) string {
	var uniqueErrors []string
	for line := range strings.SplitSeq(output, "\n") {
		if xcodeErrorLineRegex.MatchString(line) {
			msg := xcodeErrorLineRegex.ReplaceAllString(line, "")
			if !slices.Contains(uniqueErrors, msg) {
				uniqueErrors = append(uniqueErrors, msg)
			}
		}
	}
	joined := strings.Join(uniqueErrors, "; ")
	if noAccountsRegex.MatchString(output) {
		return tr("sideload.noAccountForTeam", vars{"team": team, "accounts": xcodeAccountsHint})
	}
	if certFailedRegex.MatchString(output) {
		return tr("sideload.certificateFailed", vars{
			"team":     team,
			"accounts": xcodeAccountsHint,
			"errors":   joined,
		})
	}
	if xcodeSelectRegex.MatchString(output) {
		return t("sideload.xcodeMissing")
	}
	if joined != "" {
		return joined
	}
	return strings.TrimSpace(output)
}

type mobileProvision struct {
	UUID           string
	CreationDate   time.Time
	ExpirationDate time.Time
}

func readMobileProvision(file string) (mobileProvision, error) {
	content, err := exec.Command("security", "cms", "-D", "-i", file).Output()
	if err != nil {
		return mobileProvision{}, err
	}
	var profile mobileProvision
	_, err = plist.Unmarshal(content, &profile)
	return profile, err
}

func updatePlist(file string, edit func(values map[string]any)) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	values := make(map[string]any)
	format, err := plist.Unmarshal(content, &values)
	if err != nil {
		return E.Cause(err, "read ", file)
	}
	edit(values)
	content, err = plist.Marshal(values, format)
	if err != nil {
		return err
	}
	return os.WriteFile(file, content, 0o644)
}

func isCertificateRevoked(certPrefix string) bool {
	der0, err0 := os.ReadFile(certPrefix + "0")
	der1, err1 := os.ReadFile(certPrefix + "1")
	if err0 != nil || err1 != nil {
		return false
	}
	leaf, err0 := x509.ParseCertificate(der0)
	issuer, err1 := x509.ParseCertificate(der1)
	if err0 != nil || err1 != nil || len(leaf.OCSPServer) == 0 {
		return false
	}
	query, err := ocsp.CreateRequest(leaf, issuer, nil)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, leaf.OCSPServer[0], bytes.NewReader(query))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/ocsp-request")
	resp, err := sharedHTTPClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return false
	}
	status, err := ocsp.ParseResponseForCert(answer, leaf, issuer)
	return err == nil && status.Status == ocsp.Revoked
}

func provisionWithXcode(ctx context.Context, work string, id string, team string, dev iosDevice, update func(string)) (iosSigning, error) {
	stub := filepath.Join(work, "Stub")
	products := filepath.Join(stub, "Products")
	app := filepath.Join(products, "Stub.app")
	profile := filepath.Join(app, "embedded.mobileprovision")
	if err := os.MkdirAll(filepath.Join(stub, "Stub.xcodeproj"), 0o755); err != nil {
		return iosSigning{}, err
	}
	if err := os.MkdirAll(filepath.Join(stub, "Stub"), 0o755); err != nil {
		return iosSigning{}, err
	}
	if err := os.WriteFile(filepath.Join(stub, "Stub", "main.c"), []byte("int main(void) { return 0; }\n"), 0o644); err != nil {
		return iosSigning{}, err
	}
	if err := os.WriteFile(filepath.Join(stub, "Stub.xcodeproj", "project.pbxproj"), []byte(stubPbxproj(id, team)), 0o644); err != nil {
		return iosSigning{}, err
	}

	buildStub := func() error {
		cmd := exec.CommandContext(ctx, "xcodebuild",
			"build",
			"-project", filepath.Join(stub, "Stub.xcodeproj"),
			"-scheme", "Stub",
			"-configuration", "Release",
			"-destination", "id="+dev.UDID,
			"CONFIGURATION_BUILD_DIR="+products,
			"OBJROOT="+filepath.Join(stub, "Objects"),
			"-allowProvisioningUpdates",
			"-allowProvisioningDeviceRegistration",
		)
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		var stderrBuf, fullOut bytes.Buffer
		cmd.Stderr = &stderrBuf
		if err = cmd.Start(); err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				return E.New(t("sideload.xcodebuildMissing"))
			}
			return err
		}
		scanner := bufio.NewScanner(stdoutPipe)
		scanner.Buffer(make([]byte, 64*1024), 4<<20)
		for scanner.Scan() {
			line := scanner.Text()
			fullOut.WriteString(line)
			fullOut.WriteByte('\n')
			if xcodeStepLineRegex.MatchString(line) {
				if stepWord, _, ok := strings.Cut(line, " "); ok {
					update(stepWord)
				}
			}
		}
		if err = cmd.Wait(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return E.New(explainXcodeOutput(fullOut.String()+stderrBuf.String(), team))
		}
		return nil
	}

	certPrefix := filepath.Join(work, "certificate")
	extractCerts := func() error {
		return exec.Command("codesign", "-d", "--extract-certificates="+certPrefix, app).Run()
	}

	if err := buildStub(); err != nil {
		return iosSigning{}, err
	}
	if err := extractCerts(); err != nil {
		return iosSigning{}, err
	}

	provision, _ := readMobileProvision(profile)
	period := signingPeriodInfo{creation: provision.CreationDate, expiration: provision.ExpirationDate}
	if period.expiresSoon() || isCertificateRevoked(certPrefix) {
		if provision.UUID != "" {
			home, _ := os.UserHomeDir()
			_ = os.Remove(filepath.Join(home, xcodeProfilesSubpath, provision.UUID+".mobileprovision"))
		}
		if err := buildStub(); err != nil {
			return iosSigning{}, err
		}
		if err := extractCerts(); err != nil {
			return iosSigning{}, err
		}
	}

	entitlementsPath := filepath.Join(work, "entitlements.plist")
	entitlementsXML, err := exec.Command("codesign", "-d", "--entitlements", "-", "--xml", app).Output()
	if err != nil {
		return iosSigning{}, err
	}
	if err = os.WriteFile(entitlementsPath, entitlementsXML, 0o644); err != nil {
		return iosSigning{}, err
	}
	cert0, err := os.ReadFile(certPrefix + "0")
	if err != nil {
		return iosSigning{}, err
	}
	sum := sha1.Sum(cert0)
	return iosSigning{
		identity:     strings.ToUpper(hex.EncodeToString(sum[:])),
		entitlements: entitlementsPath,
		profile:      profile,
	}, nil
}

func resignAppBundle(ctx context.Context, app string, id string, signing iosSigning, update func(string)) error {
	err := updatePlist(filepath.Join(app, "Info.plist"), func(values map[string]any) {
		values["CFBundleIdentifier"] = id
		permitted, _ := values["BGTaskSchedulerPermittedIdentifiers"].([]any)
		for i, item := range permitted {
			if name, isString := item.(string); isString && strings.HasPrefix(name, swiptBundleID+".") {
				permitted[i] = id + name[len(swiptBundleID):]
			}
		}
	})
	if err != nil {
		return err
	}

	embeddedProfile := filepath.Join(app, "embedded.mobileprovision")
	if signing.profile == "" {
		_ = os.Remove(embeddedProfile)
	} else {
		profData, err := os.ReadFile(signing.profile)
		if err != nil {
			return err
		}
		if err = os.WriteFile(embeddedProfile, profData, 0o644); err != nil {
			return err
		}
	}

	baseArgs := []string{"--force", "--sign", signing.identity, "--timestamp=none"}
	var nested []string
	if entries, err := os.ReadDir(app); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".dylib") {
				nested = append(nested, filepath.Join(app, e.Name()))
			}
		}
	}
	if fwEntries, err := os.ReadDir(filepath.Join(app, "Frameworks")); err == nil {
		for _, e := range fwEntries {
			nested = append(nested, filepath.Join(app, "Frameworks", e.Name()))
		}
	}
	for _, file := range nested {
		update(filepath.Base(file))
		if out, err := exec.CommandContext(ctx, "codesign", append(slices.Clone(baseArgs), file)...).CombinedOutput(); err != nil {
			return E.Cause(err, strings.TrimSpace(string(out)))
		}
	}
	update(filepath.Base(app))
	signAppArgs := append(slices.Clone(baseArgs), "--entitlements", signing.entitlements, app)
	if out, err := exec.CommandContext(ctx, "codesign", signAppArgs...).CombinedOutput(); err != nil {
		return E.Cause(err, strings.TrimSpace(string(out)))
	}
	return nil
}

func listXcodeTeams() ([]xcodeTeam, error) {
	idOut, err := exec.Command("security", "find-identity", "-v", "-p", "codesigning").Output()
	if err != nil {
		return nil, err
	}
	validHashes := make(map[string]bool)
	for _, m := range identityLineRegex.FindAllStringSubmatch(string(idOut), -1) {
		validHashes[m[1]] = true
	}
	certOut, err := exec.Command("security", "find-certificate", "-a", "-Z", "-p", "-c", "Apple Development").Output()
	if err != nil {
		return nil, err
	}
	var orderedIDs []string
	teamNames := make(map[string]string)
	for _, m := range certBlockRegex.FindAllStringSubmatch(string(certOut), -1) {
		if !validHashes[m[1]] {
			continue
		}
		block, _ := pem.Decode([]byte(m[2]))
		if block == nil {
			continue
		}
		cert, parseErr := x509.ParseCertificate(block.Bytes)
		if parseErr != nil || len(cert.Subject.OrganizationalUnit) == 0 {
			continue
		}
		id := cert.Subject.OrganizationalUnit[0]
		if !teamIDPattern.MatchString(id) {
			continue
		}
		var org string
		if len(cert.Subject.Organization) > 0 {
			org = strings.ReplaceAll(cert.Subject.Organization[0], `\`, "")
		}
		if _, exists := teamNames[id]; !exists {
			orderedIDs = append(orderedIDs, id)
		}
		teamNames[id] = org
	}
	teams := make([]xcodeTeam, len(orderedIDs))
	for i, id := range orderedIDs {
		teams[i] = xcodeTeam{id: id, name: teamNames[id]}
	}
	return teams, nil
}

func isXcodeSignedIn() (bool, error) {
	exported, err := exec.Command("defaults", "export", "com.apple.dt.Xcode", "-").Output()
	if err != nil {
		return false, err
	}
	var preferences struct {
		Lists map[string][]any `plist:"DVTDeveloperAccountManagerAppleIDLists"`
	}
	if _, err = plist.Unmarshal(exported, &preferences); err != nil {
		return false, err
	}
	for _, accounts := range preferences.Lists {
		if len(accounts) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func formatTeamList(teams []xcodeTeam) string {
	lines := make([]string, len(teams))
	for i, tm := range teams {
		if tm.name != "" {
			lines[i] = "  " + tm.id + "  " + tm.name
		} else {
			lines[i] = "  " + tm.id
		}
	}
	return strings.Join(lines, "\n")
}

func makeTeamChoices(teams []xcodeTeam) []choice[string] {
	choices := make([]choice[string], len(teams))
	for i, tm := range teams {
		display := tm.id
		short := tm.id
		if tm.name != "" {
			display = tm.name + "  " + tm.id
			short = tm.name
		}
		choices[i] = choice[string]{name: display, short: short, value: tm.id}
	}
	return choices
}

type targetFilter struct {
	label string
	empty string
	match func(context.Context, targetDevice) bool
}

type targetQuery struct {
	required     bool
	virtual      bool
	checkSupport bool
	filter       *targetFilter
}

func findTargetDevice(ctx context.Context, opts promptOptions, query targetQuery) (targetDevice, error) {
	if opts.team != "" && !teamIDPattern.MatchString(opts.team) {
		return targetDevice{}, usageError(tr("sideload.invalidTeam", vars{
			"value":    quoteJSON(opts.team),
			"accounts": xcodeAccountsHint,
		}))
	}
	given := opts.device
	includeAndroid := opts.team == "" || given != ""
	hasIOS := driverAvailable()
	hasAndroid := includeAndroid && adbAvailable()
	if !hasIOS && !hasAndroid {
		return targetDevice{}, E.New(t("sideload.noTools"))
	}

	searchCtx, cancelSearch := context.WithCancel(ctx)
	defer cancelSearch()

	if given != "" || !interactive(opts) {
		var mu sync.Mutex
		var devices []targetDevice
		var iosFailure error
		err := stepVoid(t("driver.lookingForDevices"), true, func(func(string)) error {
			var wg sync.WaitGroup
			if hasIOS {
				wg.Go(func() {
					lErr := listIOSDevices(searchCtx, query.virtual, func(d iosDevice) {
						td := targetDevice{platform: "ios", ios: d}
						mu.Lock()
						devices = append(devices, td)
						mu.Unlock()
						if given != "" && td.matchesIdentifier(given) {
							cancelSearch()
						}
					})
					if lErr != nil && searchCtx.Err() == nil {
						mu.Lock()
						iosFailure = lErr
						mu.Unlock()
					}
				})
			}
			if hasAndroid {
				wg.Go(func() {
					_ = listAndroidDevices(searchCtx, given, query.virtual, func(d androidDevice) {
						td := targetDevice{platform: "android", android: d}
						mu.Lock()
						devices = append(devices, td)
						mu.Unlock()
						if given != "" && td.matchesIdentifier(given) {
							cancelSearch()
						}
					})
				})
			}
			wg.Wait()
			return ctx.Err()
		})
		if err != nil {
			return targetDevice{}, err
		}
		if given != "" {
			for _, dev := range devices {
				if dev.matchesIdentifier(given) {
					return dev, nil
				}
			}
		}
		matches := devices
		if given != "" {
			matches = nil
			for _, dev := range devices {
				if sameName(labelName(dev.name()), labelName(given)) {
					matches = append(matches, dev)
				}
			}
		}
		if (given != "" || !query.required) && len(matches) == 1 {
			return matches[0], nil
		}
		if len(devices) == 0 {
			if iosFailure != nil && !hasAndroid {
				return targetDevice{}, iosFailure
			}
			return targetDevice{}, E.New(t("sideload.noDevice"))
		}
		var reason string
		switch {
		case given == "":
			reason = t("sideload.chooseDeviceHint")
		case len(matches) == 0:
			reason = tr("sideload.deviceNotFound", vars{"name": given})
		default:
			reason = tr("sideload.ambiguousDevice", vars{"name": given})
		}
		lines := make([]string, len(devices))
		for i, dev := range devices {
			lines[i] = "  " + dev.name() + "  " + dev.identifier()
		}
		return targetDevice{}, E.New(tr("sideload.connectedDevices", vars{"reason": reason}), "\n", strings.Join(lines, "\n"))
	}

	var mu sync.Mutex
	var devices []targetDevice
	var choices []choice[targetDevice]
	listeners := make(map[int]func())
	nextID := 0
	remainingSources := 0
	if hasIOS {
		remainingSources++
	}
	if hasAndroid {
		remainingSources++
	}
	pending := 0
	var failure error

	notify := func() {
		mu.Lock()
		cbs := make([]func(), 0, len(listeners))
		for _, cb := range listeners {
			cbs = append(cbs, cb)
		}
		mu.Unlock()
		for _, cb := range cbs {
			cb()
		}
	}

	subscribe := func(cb func()) func() {
		mu.Lock()
		id := nextID
		nextID++
		listeners[id] = cb
		mu.Unlock()
		return func() {
			mu.Lock()
			delete(listeners, id)
			mu.Unlock()
		}
	}

	toChoice := func(dev targetDevice) choice[targetDevice] {
		return choice[targetDevice]{
			key:   dev.key(),
			name:  dev.name() + "  " + dev.identifier(),
			short: dev.name(),
			value: dev,
		}
	}

	emitDevice := func(dev targetDevice) {
		mu.Lock()
		devices = append(devices, dev)
		if query.filter == nil {
			choices = append(choices, toChoice(dev))
			mu.Unlock()
			notify()
			return
		}
		pending++
		mu.Unlock()
		notify()
		go func() {
			matched := query.filter.match(searchCtx, dev)
			mu.Lock()
			pending--
			if searchCtx.Err() == nil && matched {
				choices = append(choices, toChoice(dev))
			}
			mu.Unlock()
			notify()
		}()
	}

	finishSource := func(err error, recordErr bool) {
		mu.Lock()
		remainingSources--
		if recordErr && err != nil && searchCtx.Err() == nil && !hasAndroid {
			failure = err
		}
		mu.Unlock()
		notify()
	}

	if hasIOS {
		go func() {
			err := listIOSDevices(searchCtx, query.virtual, func(d iosDevice) {
				emitDevice(targetDevice{platform: "ios", ios: d})
			})
			finishSource(err, true)
		}()
	}
	if hasAndroid {
		go func() {
			err := listAndroidDevices(searchCtx, "", query.virtual, func(d androidDevice) {
				emitDevice(targetDevice{platform: "android", android: d})
			})
			finishSource(err, false)
		}()
	}

	waitFor := func(ready func() bool) error {
		ch := make(chan struct{}, 1)
		unsub := subscribe(func() {
			select {
			case ch <- struct{}{}:
			default:
			}
		})
		defer unsub()
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			mu.Lock()
			fail := failure
			done := remainingSources == 0
			empty := len(choices) == 0
			isReady := ready()
			mu.Unlock()
			if fail != nil && done && empty {
				return fail
			}
			if isReady {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ch:
			}
		}
	}

	settleAutoSelect := func() error {
		mu.Lock()
		skip := query.required || len(choices) != 1 || remainingSources == 0 && pending == 0
		mu.Unlock()
		if skip {
			return nil
		}
		timer := time.NewTimer(driverAutoSelectGrace)
		defer timer.Stop()
		elapsed := false
		go func() {
			<-timer.C
			mu.Lock()
			elapsed = true
			mu.Unlock()
			notify()
		}()
		return waitFor(func() bool {
			return elapsed || len(choices) > 1 || remainingSources == 0 && pending == 0
		})
	}

	if err := stepVoid(t("driver.lookingForDevices"), true, func(func(string)) error {
		if err := waitFor(func() bool { return len(choices) > 0 || remainingSources == 0 }); err != nil {
			return err
		}
		return settleAutoSelect()
	}); err != nil {
		return targetDevice{}, err
	}

	mu.Lock()
	needFilterStep := len(choices) == 0 && pending > 0 && query.filter != nil
	mu.Unlock()
	if needFilterStep {
		if err := stepVoid(query.filter.label, true, func(func(string)) error {
			if err := waitFor(func() bool { return len(choices) > 0 || pending == 0 }); err != nil {
				return err
			}
			return settleAutoSelect()
		}); err != nil {
			return targetDevice{}, err
		}
	}

	mu.Lock()
	choiceCount := len(choices)
	devCount := len(devices)
	allSettled := remainingSources == 0 && pending == 0
	var single targetDevice
	if choiceCount == 1 {
		single = choices[0].value
	}
	mu.Unlock()

	if choiceCount == 0 {
		if devCount == 0 || query.filter == nil {
			return targetDevice{}, E.New(t("sideload.noDevice"))
		}
		return targetDevice{}, E.New(query.filter.empty)
	}
	if !query.required && allSettled && choiceCount == 1 {
		return single, nil
	}
	return selectStream(ctx, t("driver.chooseDevice"), choiceStream[targetDevice]{
		current: func() choiceSnapshot[targetDevice] {
			mu.Lock()
			defer mu.Unlock()
			var loading string
			if remainingSources > 0 {
				loading = t("driver.lookingForDevices")
			} else if pending > 0 && query.filter != nil {
				loading = query.filter.label
			}
			return choiceSnapshot[targetDevice]{
				choices:    slices.Clone(choices),
				loading:    loading,
				autoSelect: !query.required,
			}
		},
		subscribe: subscribe,
	})
}

func selectTargetDevice(ctx context.Context, opts promptOptions, query targetQuery) (targetDevice, error) {
	dev, err := findTargetDevice(ctx, opts, query)
	if err != nil {
		return targetDevice{}, err
	}
	if dev.platform == "android" {
		if opts.team != "" {
			return targetDevice{}, usageError(t("sideload.teamIOSOnly"))
		}
		authorized, err := authorizeAndroidDevice(ctx, dev.android)
		if err != nil {
			return targetDevice{}, err
		}
		if query.checkSupport {
			if err = checkAndroidSupported(authorized); err != nil {
				return targetDevice{}, err
			}
		}
		dev.android = authorized
		return dev, nil
	}
	trusted, err := trustIOSDevice(ctx, dev.ios)
	if err != nil {
		return targetDevice{}, err
	}
	dev.ios = trusted
	return dev, nil
}

type installedAppCache struct {
	mu      sync.Mutex
	ios     map[string][]swiptInstalledApp
	android map[string]*iosApplication
	seenAnd map[string]bool
}

func newInstalledAppCache() *installedAppCache {
	return &installedAppCache{
		ios:     make(map[string][]swiptInstalledApp),
		android: make(map[string]*iosApplication),
		seenAnd: make(map[string]bool),
	}
}

func sideloadedDeviceFilter(cache *installedAppCache, empty string) *targetFilter {
	return &targetFilter{
		label: t("sideload.looking"),
		empty: empty,
		match: func(ctx context.Context, dev targetDevice) bool {
			if dev.platform == "android" {
				if !dev.android.authorized {
					return true
				}
				app, err := androidSwiptApp(ctx, dev.android)
				if err != nil {
					return ctx.Err() == nil
				}
				cache.mu.Lock()
				cache.android[dev.android.id] = app
				cache.seenAnd[dev.android.id] = true
				cache.mu.Unlock()
				return app != nil
			}
			found, err := listSwiptApps(ctx, dev.ios)
			if err != nil {
				return ctx.Err() == nil
			}
			cache.mu.Lock()
			cache.ios[dev.ios.UDID] = found
			cache.mu.Unlock()
			return len(found) > 0
		},
	}
}

func locateIOSInstallation(ctx context.Context, opts promptOptions, dev iosDevice, fresh bool, preloaded []swiptInstalledApp, hasPreloaded bool) (string, *iosApplication, error) {
	found := preloaded
	if !hasPreloaded {
		var err error
		found, err = step(tr("sideload.checking", vars{"device": dev.Name}), true, func(func(string)) ([]swiptInstalledApp, error) {
			return listSwiptApps(ctx, dev)
		})
		if err != nil {
			return "", nil, err
		}
	}
	if dev.Virtual {
		for _, app := range found {
			if app.BundleIdentifier == swiptBundleID {
				a := app.iosApplication
				return "", &a, nil
			}
		}
		return "", nil, nil
	}
	if opts.team != "" {
		if !teamIDPattern.MatchString(opts.team) {
			return "", nil, usageError(tr("sideload.invalidTeam", vars{
				"value":    quoteJSON(opts.team),
				"accounts": xcodeAccountsHint,
			}))
		}
		for _, app := range found {
			if app.team == opts.team {
				a := app.iosApplication
				return opts.team, &a, nil
			}
		}
		return opts.team, nil, nil
	}
	if len(found) > 1 {
		var known []xcodeTeam
		if runtime.GOOS == "darwin" {
			known, _ = listXcodeTeams()
		}
		teams := make([]xcodeTeam, len(found))
		for i, app := range found {
			var tmName string
			for _, k := range known {
				if k.id == app.team {
					tmName = k.name
					break
				}
			}
			teams[i] = xcodeTeam{id: app.team, name: tmName}
		}
		chosenTeam, err := choose(ctx, opts, t("sideload.chooseTeam"), makeTeamChoices(teams), E.New(tr("sideload.ambiguousTeam", vars{"device": dev.Name}), "\n", formatTeamList(teams)))
		if err != nil {
			return "", nil, err
		}
		for _, app := range found {
			if app.team == chosenTeam {
				a := app.iosApplication
				return chosenTeam, &a, nil
			}
		}
		return chosenTeam, nil, nil
	}
	if len(found) == 0 && fresh {
		if runtime.GOOS != "darwin" {
			return "", nil, E.New(t("sideload.needsMacOS"))
		}
		teams, err := listXcodeTeams()
		if err != nil {
			return "", nil, err
		}
		if len(teams) == 0 {
			signedIn, signErr := isXcodeSignedIn()
			if signErr != nil {
				return "", nil, signErr
			}
			if signedIn {
				return "", nil, E.New(tr("sideload.noCertificate", vars{"accounts": xcodeAccountsHint}))
			}
			return "", nil, E.New(tr("sideload.noAccount", vars{"accounts": xcodeAccountsHint}))
		}
		if slices.ContainsFunc(teams, func(tm xcodeTeam) bool { return tm.id == swiptBundleTeam }) {
			return swiptBundleTeam, nil, nil
		}
		if len(teams) == 1 {
			return teams[0].id, nil, nil
		}
		chosenTeam, err := choose(ctx, opts, t("sideload.chooseTeam"), makeTeamChoices(teams), E.New(t("sideload.chooseTeamHint"), "\n", formatTeamList(teams)))
		if err != nil {
			return "", nil, err
		}
		return chosenTeam, nil, nil
	}
	if len(found) > 0 {
		a := found[0].iosApplication
		return found[0].team, &a, nil
	}
	return "", nil, nil
}

func locateAndroidInstallation(ctx context.Context, dev androidDevice, cache *installedAppCache) (*iosApplication, error) {
	if cache != nil {
		cache.mu.Lock()
		app, seen := cache.android[dev.id], cache.seenAnd[dev.id]
		cache.mu.Unlock()
		if seen {
			return app, nil
		}
	}
	return step(tr("sideload.checking", vars{"device": dev.name}), true, func(func(string)) (*iosApplication, error) {
		return androidSwiptApp(ctx, dev)
	})
}

func appBuildText(app iosApplication) string {
	return "Swipt " + app.Version + " (" + app.BundleVersion + ")"
}

func querySigningPeriod(ctx context.Context, dev iosDevice, id string, team string) (signingPeriodInfo, error) {
	wantedNames := []string{
		"iOS Team Provisioning Profile: " + id,
		"iOS Team Provisioning Profile: *",
	}
	profiles, err := step(tr("sideload.checking", vars{"device": dev.Name}), true, func(func(string)) ([]iosProfile, error) {
		return iosProvisioningProfiles(ctx, dev)
	})
	if err != nil {
		return signingPeriodInfo{}, err
	}
	var latest signingPeriodInfo
	for _, prof := range profiles {
		if prof.TeamIdentifier != team || !slices.Contains(wantedNames, prof.Name) {
			continue
		}
		cTime, _ := time.Parse(time.RFC3339, prof.CreationDate)
		eTime, _ := time.Parse(time.RFC3339, prof.ExpirationDate)
		if eTime.After(latest.expiration) {
			latest = signingPeriodInfo{creation: cTime, expiration: eTime}
		}
	}
	return latest, nil
}

func resolveInstallPasscode(ctx context.Context, opts *sideloadFlags, promptOpts promptOptions, dev targetDevice, current *iosApplication) (*passcodeConfig, error) {
	if current == nil && !dev.virtual() && interactive(promptOpts) && !opts.passcode.hasPasscode() && !opts.passcode.hasType() && !opts.setup.noSetup {
		return askPasscode(ctx, dev.platform)
	}
	return passcodeOf(opts.passcode, dev.platform)
}

func findInstalledTarget(ctx context.Context, opts promptOptions, checkSupport bool) (targetDevice, string, iosApplication, error) {
	cache := newInstalledAppCache()
	dev, err := selectTargetDevice(ctx, opts, targetQuery{
		required:     true,
		virtual:      true,
		checkSupport: checkSupport,
		filter:       sideloadedDeviceFilter(cache, t("sideload.noneInstalledHint")),
	})
	if err != nil {
		return targetDevice{}, "", iosApplication{}, err
	}
	if dev.platform == "android" {
		current, err := locateAndroidInstallation(ctx, dev.android, cache)
		if err != nil {
			return targetDevice{}, "", iosApplication{}, err
		}
		if current == nil {
			return targetDevice{}, "", iosApplication{}, E.New(tr("sideload.notInstalledHint", vars{"device": dev.name()}))
		}
		return dev, "", *current, nil
	}
	cache.mu.Lock()
	preloaded, hasPre := cache.ios[dev.ios.UDID]
	cache.mu.Unlock()
	team, current, err := locateIOSInstallation(ctx, opts, dev.ios, false, preloaded, hasPre)
	if err != nil {
		return targetDevice{}, "", iosApplication{}, err
	}
	if current == nil {
		if team == "" {
			return targetDevice{}, "", iosApplication{}, E.New(tr("sideload.notInstalledHint", vars{"device": dev.name()}))
		}
		return targetDevice{}, "", iosApplication{}, E.New(tr("sideload.notInstalledByTeamHint", vars{"device": dev.name(), "team": team}))
	}
	return dev, team, *current, nil
}

func downloadCachedIPA(ctx context.Context, release resolvedRelease) (string, error) {
	dir := sideloadDownloadsDir()
	name := fmt.Sprintf("Swipt-%d", release.asset.ID)
	target := filepath.Join(dir, name)
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return target, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var previous []string
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if cachedAppDirRegex.MatchString(e.Name()) {
				previous = append(previous, filepath.Join(dir, e.Name()))
			}
		}
	}
	partial := target + ".download"
	_ = os.RemoveAll(partial)
	diskImgDir, _ := diskImageDirectory()

	if err := stepVoid(tr("sideload.downloading", vars{
		"version": release.version,
		"build":   release.build,
		"release": release.tag,
	}), false, func(update func(string)) error {
		return extractRemoteZip(
			remoteZipReader{
				size: release.asset.Size,
				read: func(start int64, end int64, received func(int)) ([]byte, error) {
					return downloadGitHubRange(ctx, release.asset.BrowserDownloadURL, start, end, received)
				},
			},
			partial,
			func(entry string) []string {
				var cands []string
				if m := diskImageEntryRegex.FindStringSubmatch(entry); m != nil && diskImgDir != "" {
					cands = append(cands, filepath.Join(diskImgDir, filepath.FromSlash(m[1])))
				}
				for _, prev := range previous {
					cands = append(cands, filepath.Join(prev, filepath.FromSlash(entry)))
				}
				return cands
			},
			func(received int64, total int64) {
				update(progressText(received, total))
			},
		)
	}); err != nil {
		return "", err
	}
	if err := os.Rename(partial, target); err != nil {
		return "", err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.Name() != name && cachedCleanupRegex.MatchString(e.Name()) {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
	return target, nil
}

func downloadCachedAPK(ctx context.Context, release resolvedRelease) (string, error) {
	dir := sideloadDownloadsDir()
	name := fmt.Sprintf("Swipt-%d.apk", release.asset.ID)
	target := filepath.Join(dir, name)
	if isRegularFile(target) {
		return target, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	partial := target + ".download"
	if err := stepVoid(tr("sideload.downloading", vars{
		"version": release.version,
		"build":   release.build,
		"release": release.tag,
	}), false, func(update func(string)) error {
		return downloadGitHubFile(ctx, release.asset.URL, partial, update)
	}); err != nil {
		return "", err
	}
	if err := os.Rename(partial, target); err != nil {
		return "", err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.Name() != name && strings.HasSuffix(e.Name(), ".apk") {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	return target, nil
}

func prepareIOSDiskImage(ctx context.Context, dev iosDevice) error {
	if dev.Virtual {
		return nil
	}
	err := stepVoid(tr("sideload.preparingDiskImage", vars{"device": dev.Name}), true, func(func(string)) error {
		return iosMountDiskImage(ctx, dev)
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprintln(os.Stderr, tr("sideload.diskImageFailed", vars{
			"device": dev.Name,
			"error":  err.Error(),
		}))
	}
	return nil
}

func confirmAppDowngrade(ctx context.Context, opts *sideloadFlags, promptOpts promptOptions, deviceName string, current iosApplication, release resolvedRelease, updateOnly bool) (int, vars, bool, error) {
	installed, _ := strconv.Atoi(current.BundleVersion)
	params := vars{
		"build":        appBuildText(current),
		"device":       deviceName,
		"release":      release.tag,
		"releaseBuild": release.build,
	}
	asks := !updateOnly && !opts.force && installed > release.build && interactive(promptOpts)
	if installed >= release.build && !asks {
		if installed == release.build {
			fmt.Println(tr("sideload.upToDate", params))
		} else {
			fmt.Println(tr("sideload.laterThanRelease", params))
		}
	}
	if asks {
		versions := vars{
			"device":         deviceName,
			"version":        current.Version + " (" + current.BundleVersion + ")",
			"releaseVersion": fmt.Sprintf("%s (%d)", release.version, release.build),
		}
		promptMsg := tr("sideload.downgradeToStablePrompt", versions)
		if release.tag == "nightly" {
			promptMsg = tr("sideload.downgradePrompt", versions)
		}
		replaces, err := selectStream(ctx, promptMsg, choiceStream[bool]{
			current: func() choiceSnapshot[bool] {
				return choiceSnapshot[bool]{
					choices: []choice[bool]{
						{name: t("sideload.downgrade"), value: true},
						{name: t("noThanks"), value: false},
					},
				}
			},
			subscribe: func(func()) func() { return func() {} },
		})
		return installed, params, replaces, err
	}
	return installed, params, !updateOnly && opts.force, nil
}

func installOnVirtualGuest(ctx context.Context, dev iosDevice, id string, app string) error {
	work, err := os.MkdirTemp("", "swipt-guest-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	signed := filepath.Join(work, "Payload", filepath.Base(app))
	if out, err := exec.CommandContext(ctx, "ditto", app, signed).CombinedOutput(); err != nil {
		return E.Cause(err, strings.TrimSpace(string(out)))
	}
	if err := stepVoid(t("sideload.resigning"), false, func(update func(string)) error {
		entitlements := filepath.Join(work, "entitlements.plist")
		if err := os.WriteFile(entitlements, []byte(guestEntitlementsXML(id)), 0o644); err != nil {
			return err
		}
		if err := updatePlist(filepath.Join(signed, "Info.plist"), func(values map[string]any) {
			values["AppGroupIdentifier"] = guestTeamID + "." + id
		}); err != nil {
			return err
		}
		return resignAppBundle(ctx, signed, id, iosSigning{identity: "-", entitlements: entitlements}, update)
	}); err != nil {
		return err
	}
	return stepVoid(tr("sideload.installing", vars{"device": dev.Name}), false, func(func(string)) error {
		return iosInstallApp(ctx, dev, signed, id)
	})
}

func unlockRunningSwiptIfPresent(ctx context.Context, deviceName string) error {
	running, err := step(tr("sideload.checking", vars{"device": deviceName}), true, func(func(string)) (*clientConnection, error) {
		return runningSwipt(ctx, deviceName)
	})
	if err != nil || running == nil {
		return err
	}
	return stepVoid(t("sideload.unlocking"), true, func(func(string)) error {
		_, err := tryUnlock(ctx, running)
		return err
	})
}

func printPublishedAPI(ctx context.Context, deviceName string) error {
	found, err := step(tr("sideload.checking", vars{"device": deviceName}), true, func(func(string)) (*publishedService, error) {
		return findPublished(ctx, deviceName)
	})
	if err != nil {
		return err
	}
	if found == nil {
		fmt.Fprintln(os.Stderr, tr("sideload.notOnNetwork", vars{"device": deviceName}))
		return nil
	}
	u := found.url
	if found.authenticates {
		u = withToken(u, "TOKEN")
	}
	fmt.Println(columns([][]string{
		{"CLI", u},
		{"MCP", u + "/mcp"},
	}))
	return nil
}

func configureAndOpenAndroid(ctx context.Context, setup setupFlags, dev androidDevice, passcode *passcodeConfig) error {
	publishes := !setup.noSetupAPI
	outcome, err := step(tr("sideload.opening", vars{"device": dev.name}), false, func(update func(string)) (androidSetupOutcome, error) {
		if passcode != nil {
			update(t("sideload.settingUpAutoUnlock"))
		}
		return setupAndroidApp(ctx, dev, passcode, publishes, func(mode string) {
			if mode == "Root" {
				update(tr("sideload.allowRoot", vars{"device": dev.name}))
			} else {
				update(tr("sideload.allowShizuku", vars{"device": dev.name}))
			}
		})
	})
	if err != nil {
		return err
	}
	if !outcome.ready {
		fmt.Println(tr("sideload.needsPrivilege", vars{"device": dev.name}))
		return nil
	}
	fmt.Println(tr("sideload.running", vars{"app": "Swipt"}))
	if !publishes {
		return nil
	}
	if dev.virtual && outcome.port > 0 {
		if err = forwardAndroidPort(ctx, dev, outcome.port); err != nil {
			return err
		}
		base := fmt.Sprintf("http://127.0.0.1:%d", outcome.port)
		u := base
		if outcome.authenticates {
			u = withToken(base, "TOKEN")
		}
		fmt.Println(columns([][]string{
			{"CLI", u},
			{"MCP", u + "/mcp"},
		}))
		return nil
	}
	return printPublishedAPI(ctx, dev.name)
}

func pairIOSApp(ctx context.Context, dev iosDevice, id string, overwrite bool) (bool, error) {
	if !overwrite {
		alreadyPaired, err := step(tr("sideload.checking", vars{"device": dev.Name}), true, func(func(string)) (bool, error) {
			return hasAppPairing(ctx, dev, id)
		})
		if err != nil {
			return false, err
		}
		if alreadyPaired {
			return false, nil
		}
	}
	err := stepVoid(tr("driver.pairing", vars{"device": dev.Name}), false, func(func(string)) error {
		return saveAppPairing(ctx, dev, id)
	})
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		fmt.Fprintln(os.Stderr, tr("sideload.pairingFailed", vars{"error": err.Error()}))
		return false, nil
	}
	return true, nil
}

func launchIOSAppHandlingState(ctx context.Context, dev iosDevice, id string) error {
	err := stepVoid(tr("sideload.opening", vars{"device": dev.Name}), false, func(func(string)) error {
		return iosLaunchApp(ctx, dev, id, nil)
	})
	if err == nil {
		return nil
	}
	if _, ok := failedWithDriverCode(err, driverErrUntrusted); ok {
		if sErr := stepVoid(tr("sideload.openingSettings", vars{"device": dev.Name}), false, func(func(string)) error {
			return iosOpenSettings(ctx, dev, "prefs:root=General&path=ManagedConfigurationList")
		}); sErr != nil {
			return sErr
		}
		fmt.Println(tr("sideload.untrusted", vars{"device": dev.Name}))
		return nil
	}
	if _, ok := failedWithDriverCode(err, driverErrLocked); ok {
		fmt.Println(tr("sideload.opensAfterUnlock", vars{"device": dev.Name}))
		return nil
	}
	return err
}

func launchIOSAppUnlocking(ctx context.Context, dev iosDevice, id string, args []string) error {
	err := iosLaunchApp(ctx, dev, id, args)
	if err == nil {
		return nil
	}
	if _, ok := failedWithDriverCode(err, driverErrLocked); !ok {
		return err
	}
	passcode, pErr := savedAppPasscode(ctx, dev, id)
	if pErr != nil {
		return pErr
	}
	if passcode == nil {
		return err
	}
	token := randomToken()
	driven, sErr := serveDriverProcess(ctx, dev.UDID, passcode, token, false)
	if sErr != nil {
		return sErr
	}
	defer driven.stopAndWait()
	serving, wErr := driven.waitServing(ctx, token)
	if wErr != nil {
		return wErr
	}
	failure, uErr := tryUnlock(ctx, newClient(serving.Local))
	if uErr != nil {
		return uErr
	}
	if failure != "" {
		return E.New(failure)
	}
	driven.stopAndWait()
	return iosLaunchApp(ctx, dev, id, args)
}

func trustMessagesJSON() string {
	payload := map[string]string{
		"unlockToContinue": t("sideload.unlockPrompt"),
		"unlocking":        t("sideload.unlocking"),
		"trusting":         tr("sideload.trusting", vars{"developer": "{developer}"}),
		"running":          tr("sideload.running", vars{"app": "{app}"}),
		"trusted":          tr("sideload.trusted", vars{"developer": "{developer}"}),
	}
	encoded, _ := marshalJSONString(payload, "")
	return encoded
}

func trustAndOpenIOS(ctx context.Context, setup setupFlags, dev iosDevice, id string, given *passcodeConfig, updated bool) error {
	publishes := !setup.noSetupAPI
	trustScriptBytes, err := clidata.Assets.ReadFile("sideload/trust.js")
	if err != nil {
		return err
	}
	trustScript := string(trustScriptBytes)
	messagesJSON := trustMessagesJSON()

	var bufferedLines []*proto.ConsoleOutput
	var scriptFailure *proto.ScriptError
	passcode := given

	stepErr := stepVoid(tr("sideload.opening", vars{"device": dev.Name}), false, func(update func(string)) error {
		if updated {
			var launchArgs []string
			if publishes {
				launchArgs = []string{publishLocalArgument}
			}
			lErr := launchIOSAppUnlocking(ctx, dev, id, launchArgs)
			if lErr == nil {
				return nil
			}
			_, isUntrusted := failedWithDriverCode(lErr, driverErrUntrusted)
			_, isLocked := failedWithDriverCode(lErr, driverErrLocked)
			if !isUntrusted && !isLocked {
				return lErr
			}
		}
		if passcode == nil {
			passcode, _ = savedAppPasscode(ctx, dev, id)
		}
		if tErr := iosTerminateApp(ctx, dev, id); tErr != nil {
			return tErr
		}
		unlockMode := ""
		if passcode != nil {
			unlockMode = "passcode"
		} else if isTTY(os.Stderr) {
			unlockMode = "wait"
		}

		var driven *runningDriverHandle
		var localEndpoint parsedEndpoint
		for {
			token := randomToken()
			var startErr error
			driven, startErr = serveDriverProcess(ctx, dev.UDID, passcode, token, false)
			if startErr != nil {
				return startErr
			}
			serving, waitErr := driven.waitServing(ctx, token)
			if waitErr == nil {
				localEndpoint = serving.Local
				break
			}
			driven.stopAndWait()
			if _, notListed := failedWithDriverCode(waitErr, driverErrDeviceNotListed); !notListed || unlockMode != "wait" {
				return waitErr
			}
			update(tr("sideload.waiting", vars{"device": dev.Name}))
			if wDevErr := iosWaitForDevice(ctx, dev); wDevErr != nil {
				return wDevErr
			}
		}
		defer driven.stopAndWait()

		client := newClient(localEndpoint)
		runTrust := func(extraArgs []string) error {
			reqArgs := append([]string{messagesJSON}, extraArgs...)
			sErr := invokeServerStream[proto.ExecuteResponse](ctx, client, "/swipt.REPLService/Execute", &proto.ExecuteRequest{
				Code:    trustScript,
				Args:    reqArgs,
				Program: true,
			}, func(resp *proto.ExecuteResponse) error {
				switch part := resp.Part.(type) {
				case *proto.ExecuteResponse_Console:
					if part.Console.Level == proto.LogLevel_LOG_LEVEL_DEBUG {
						update(part.Console.Text)
					} else {
						bufferedLines = append(bufferedLines, part.Console)
					}
				case *proto.ExecuteResponse_Error:
					scriptFailure = part.Error
				}
				return nil
			})
			if sErr != nil {
				return sErr
			}
			if scriptFailure != nil {
				return E.New(scriptFailure.Message)
			}
			return nil
		}

		var launchArgs []string
		var promptArgs []string
		if publishes {
			launchArgs = []string{setupLaunchArgument, publishLocalArgument}
		} else {
			promptArgs = []string{"no-prompts"}
		}

		if rErr := runTrust(append([]string{id, "unlock", unlockMode, ""}, promptArgs...)); rErr != nil {
			return rErr
		}
		update("")
		if lErr := iosLaunchApp(ctx, dev, id, launchArgs); lErr != nil {
			de, isUntrusted := failedWithDriverCode(lErr, driverErrUntrusted)
			if !isUntrusted {
				return lErr
			}
			if rErr := runTrust(append([]string{id, "trust", "", de.message}, promptArgs...)); rErr != nil {
				return rErr
			}
			update("")
			if lErr2 := iosLaunchApp(ctx, dev, id, launchArgs); lErr2 != nil {
				return lErr2
			}
		}
		if publishes {
			if rErr := runTrust([]string{id, "prompts"}); rErr != nil {
				return rErr
			}
		}
		return nil
	})

	for _, out := range bufferedLines {
		if out.Level == proto.LogLevel_LOG_LEVEL_ERROR || out.Level == proto.LogLevel_LOG_LEVEL_WARN {
			fmt.Fprintln(os.Stderr, out.Text)
		} else {
			fmt.Println(out.Text)
		}
	}
	if stepErr != nil && scriptFailure == nil {
		return stepErr
	}
	if scriptFailure != nil {
		if passcode == nil && scriptFailure.Name == "UnavailableError" && deviceLockedMsgRegex.MatchString(scriptFailure.Message) {
			return E.New(tr("sideload.locked", vars{"device": dev.Name, "message": scriptFailure.Message}))
		}
		return printScriptError(scriptFailure)
	}
	return nil
}

func openConfiguredIOS(ctx context.Context, setup setupFlags, dev iosDevice, id string, passcode *passcodeConfig, updated bool) error {
	publishes := !setup.noSetupAPI
	if dev.Virtual {
		if err := stepVoid(tr("sideload.opening", vars{"device": dev.Name}), false, func(func(string)) error {
			if err := saveAppPreferences(ctx, dev, id, map[string]any{
				"autoUnlockSetUp":              true,
				"developerLocalNetworkEnabled": publishes,
			}); err != nil {
				return err
			}
			if publishes {
				if err := iosConfigureVirtual(ctx, dev, id, "Swipt"); err != nil {
					return err
				}
			}
			return iosLaunchApp(ctx, dev, id, nil)
		}); err != nil {
			return err
		}
	} else {
		if err := trustAndOpenIOS(ctx, setup, dev, id, passcode, updated); err != nil {
			return err
		}
	}
	if publishes {
		return printPublishedAPI(ctx, dev.Name)
	}
	return nil
}

func installAndOpenApp(ctx context.Context, setup setupFlags, dev targetDevice, id string, current *iosApplication, appPath string, build int, passcode *passcodeConfig, saves bool) error {
	if current != nil {
		if err := unlockRunningSwiptIfPresent(ctx, dev.name()); err != nil {
			return err
		}
	}
	currentBuild := 0
	if current != nil {
		currentBuild, _ = strconv.Atoi(current.BundleVersion)
	}
	if dev.platform == "android" {
		if err := stepVoid(tr("sideload.installing", vars{"device": dev.name()}), false, func(func(string)) error {
			return installAndroidAPK(ctx, dev.android, appPath, current != nil && currentBuild >= build)
		}); err != nil {
			return err
		}
		result, err := step(tr("sideload.checking", vars{"device": dev.name()}), true, func(func(string)) (*iosApplication, error) {
			return androidSwiptApp(ctx, dev.android)
		})
		if err != nil {
			return err
		}
		resBuild := 0
		if result != nil {
			resBuild, _ = strconv.Atoi(result.BundleVersion)
		}
		if result == nil || resBuild != build {
			if result == nil {
				return E.New(dev.name(), " does not list ", id, " after the install")
			}
			return E.New(dev.name(), " has ", appBuildText(*result), " after the install")
		}
		params := vars{"build": appBuildText(*result), "device": dev.name()}
		if current != nil && currentBuild < build {
			fmt.Println(tr("sideload.updated", params))
		} else {
			fmt.Println(tr("sideload.installed", params))
		}
		if setup.noSetup {
			return stepVoid(tr("sideload.opening", vars{"device": dev.name()}), false, func(func(string)) error {
				return launchAndroidApp(ctx, dev.android)
			})
		}
		var savedPass *passcodeConfig
		if saves {
			savedPass = passcode
		}
		return configureAndOpenAndroid(ctx, setup, dev.android, savedPass)
	}

	if err := prepareIOSDiskImage(ctx, dev.ios); err != nil {
		return err
	}
	if dev.ios.Virtual {
		if err := installOnVirtualGuest(ctx, dev.ios, id, appPath); err != nil {
			return err
		}
	} else {
		if err := stepVoid(tr("sideload.installing", vars{"device": dev.name()}), false, func(func(string)) error {
			return iosInstallApp(ctx, dev.ios, appPath, id)
		}); err != nil {
			return err
		}
	}
	if saves && passcode != nil {
		if err := stepVoid(t("sideload.settingUpAutoUnlock"), false, func(func(string)) error {
			return setUpAutoUnlock(ctx, dev.ios, id, *passcode)
		}); err != nil {
			return err
		}
	}
	allApps, err := step(tr("sideload.checking", vars{"device": dev.name()}), true, func(func(string)) ([]iosApplication, error) {
		return iosApps(ctx, dev.ios)
	})
	if err != nil {
		return err
	}
	var installed *iosApplication
	for i := range allApps {
		if allApps[i].BundleIdentifier == id {
			installed = &allApps[i]
			break
		}
	}
	resBuild := 0
	if installed != nil {
		resBuild, _ = strconv.Atoi(installed.BundleVersion)
	}
	if installed == nil || resBuild != build {
		if installed == nil {
			return E.New(dev.name(), " does not list ", id, " after the install")
		}
		return E.New(dev.name(), " has ", appBuildText(*installed), " after the install")
	}
	params := vars{"build": appBuildText(*installed), "device": dev.name()}
	if current != nil && currentBuild < build {
		fmt.Println(tr("sideload.updated", params))
	} else {
		fmt.Println(tr("sideload.installed", params))
	}
	if !dev.ios.Virtual {
		provision, err := readMobileProvision(filepath.Join(appPath, "embedded.mobileprovision"))
		if err == nil {
			fmt.Println(tr("sideload.expiration", vars{"expiration": expirationText(provision.ExpirationDate)}))
		}
	}
	if setup.noSetup {
		return launchIOSAppHandlingState(ctx, dev.ios, id)
	}
	paired := false
	if !setup.noSetupPair {
		paired, err = pairIOSApp(ctx, dev.ios, id, false)
		if err != nil {
			return err
		}
	}
	return openConfiguredIOS(ctx, setup, dev.ios, id, passcode, current != nil && !paired)
}

func deployAndroidSideload(ctx context.Context, opts *sideloadFlags, promptOpts promptOptions, dev androidDevice, current *iosApplication, updateOnly bool) error {
	td := targetDevice{platform: "android", android: dev}
	passcode, err := resolveInstallPasscode(ctx, opts, promptOpts, td, current)
	if err != nil {
		return err
	}
	release, err := step(t("sideload.checkingRelease"), true, func(func(string)) (resolvedRelease, error) {
		return findSwiptRelease(ctx, opts.nightly, "android")
	})
	if err != nil {
		return err
	}
	if current != nil {
		installed, _, replaces, err := confirmAppDowngrade(ctx, opts, promptOpts, dev.name, *current, release, updateOnly)
		if err != nil {
			return err
		}
		if !replaces && installed >= release.build {
			saves := !updateOnly && passcode != nil
			if !saves {
				return nil
			}
			if opts.setup.noSetup {
				return stepVoid(tr("sideload.opening", vars{"device": dev.name}), false, func(func(string)) error {
					return launchAndroidApp(ctx, dev)
				})
			}
			return configureAndOpenAndroid(ctx, opts.setup, dev, passcode)
		}
	}
	apk, err := downloadCachedAPK(ctx, release)
	if err != nil {
		return err
	}
	return installAndOpenApp(ctx, opts.setup, td, swiptBundleID, current, apk, release.build, passcode, !updateOnly)
}

func deployIOSSideload(ctx context.Context, opts *sideloadFlags, promptOpts promptOptions, dev iosDevice, team string, current *iosApplication, updateOnly bool) error {
	td := targetDevice{platform: "ios", ios: dev}
	passcode, err := resolveInstallPasscode(ctx, opts, promptOpts, td, current)
	if err != nil {
		return err
	}
	release, err := step(t("sideload.checkingRelease"), true, func(func(string)) (resolvedRelease, error) {
		return findSwiptRelease(ctx, opts.nightly, "ios")
	})
	if err != nil {
		return err
	}
	id := swiptBundleID
	if team != "" && team != swiptBundleTeam {
		id = swiptBundleID + "." + team
	}
	if current != nil {
		var signing *signingPeriodInfo
		if team != "" {
			sp, spErr := querySigningPeriod(ctx, dev, id, team)
			if spErr != nil {
				return spErr
			}
			signing = &sp
		}
		installed, params, replaces, err := confirmAppDowngrade(ctx, opts, promptOpts, dev.Name, *current, release, updateOnly)
		if err != nil {
			return err
		}
		if !replaces && installed >= release.build && (signing == nil || !signing.expiresSoon()) {
			if signing != nil && !signing.expiration.IsZero() {
				fmt.Println(tr("sideload.expiration", vars{"expiration": expirationText(signing.expiration)}))
			}
			saves := !updateOnly && passcode != nil
			pairs := false
			if !opts.setup.noSetup && !opts.setup.noSetupPair {
				hasPair, pErr := step(tr("sideload.checking", vars{"device": dev.Name}), true, func(func(string)) (bool, error) {
					return hasAppPairing(ctx, dev, id)
				})
				if pErr != nil {
					return pErr
				}
				pairs = !hasPair
			}
			if !saves && !pairs {
				return nil
			}
			if err = prepareIOSDiskImage(ctx, dev); err != nil {
				return err
			}
			if saves {
				if err = stepVoid(t("sideload.settingUpAutoUnlock"), false, func(func(string)) error {
					return setUpAutoUnlock(ctx, dev, id, *passcode)
				}); err != nil {
					return err
				}
			}
			if opts.setup.noSetup {
				return launchIOSAppHandlingState(ctx, dev, id)
			}
			paired := false
			if pairs {
				paired, err = pairIOSApp(ctx, dev, id, true)
				if err != nil {
					return err
				}
			}
			if saves || paired {
				return openConfiguredIOS(ctx, opts.setup, dev, id, passcode, false)
			}
			return nil
		}
		if !replaces && installed > release.build {
			return E.New(tr("sideload.renewalNeedsDowngrade", params))
		}
	}
	if team != "" && runtime.GOOS != "darwin" {
		return E.New(t("sideload.needsMacOS"))
	}
	work, err := os.MkdirTemp("", "swipt-sideload-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	var signing *iosSigning
	if team != "" {
		teamLabel := team
		if teams, tErr := listXcodeTeams(); tErr == nil {
			for _, tm := range teams {
				if tm.id == team && tm.name != "" {
					teamLabel = tm.name
					break
				}
			}
		}
		s, sErr := step(tr("sideload.preparingSigning", vars{"team": teamLabel}), false, func(update func(string)) (iosSigning, error) {
			return provisionWithXcode(ctx, work, id, team, dev, update)
		})
		if sErr != nil {
			return sErr
		}
		signing = &s
	}
	cached, err := downloadCachedIPA(ctx, release)
	if err != nil {
		return err
	}
	var appPath string
	if signing == nil {
		appPath, err = unpackCachedIPA(cached, work)
	} else {
		appPath, err = step(t("sideload.resigning"), false, func(update func(string)) (string, error) {
			unpacked, uErr := unpackCachedIPA(cached, work)
			if uErr != nil {
				return "", uErr
			}
			if rErr := resignAppBundle(ctx, unpacked, id, *signing, update); rErr != nil {
				return "", rErr
			}
			return unpacked, nil
		})
	}
	if err != nil {
		return err
	}
	return installAndOpenApp(ctx, opts.setup, td, id, current, appPath, release.build, passcode, !updateOnly)
}

func sideloadCommand() *cobra.Command {
	var device, team string
	cmd := &cobra.Command{
		Use:   "sideload",
		Short: t("commands.sideload.description"),
	}
	stringFlag(cmd.PersistentFlags(), &device, "device", "d", "NAME|ID", t("flags.device"))
	stringFlag(cmd.PersistentFlags(), &team, "team", "", "ID", t("flags.team"))

	var install sideloadFlags
	installCmd := &cobra.Command{
		Use:   "install",
		Short: t("commands.sideload.install.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			ctx, opts := c.Context(), &install
			opts.device, opts.team = device, team
			if err := validatePasscodeType(opts.passcode); err != nil {
				return err
			}
			promptOpts := opts.promptOptions()
			dev, err := selectTargetDevice(ctx, promptOpts, targetQuery{required: true, virtual: true, checkSupport: true})
			if err != nil {
				return err
			}
			if dev.platform == "android" {
				current, err := locateAndroidInstallation(ctx, dev.android, nil)
				if err != nil {
					return err
				}
				return deployAndroidSideload(ctx, opts, promptOpts, dev.android, current, false)
			}
			team, current, err := locateIOSInstallation(ctx, promptOpts, dev.ios, true, nil, false)
			if err != nil {
				return err
			}
			return deployIOSSideload(ctx, opts, promptOpts, dev.ios, team, current, false)
		},
	}
	install.passcode.bind(installCmd.Flags(), t("commands.sideload.passcode"), t("flags.sideloadPasscodeType"))
	installCmd.Flags().BoolVar(&install.nightly, "nightly", false, t("flags.nightly"))
	installCmd.Flags().BoolVar(&install.force, "force", false, t("commands.sideload.install.force"))
	install.setup.bindAll(installCmd.Flags())

	var update sideloadFlags
	updateCmd := &cobra.Command{
		Use:   "update",
		Short: t("commands.sideload.update.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			ctx, opts := c.Context(), &update
			opts.device, opts.team = device, team
			if err := validatePasscodeType(opts.passcode); err != nil {
				return err
			}
			promptOpts := opts.promptOptions()
			dev, team, current, err := findInstalledTarget(ctx, promptOpts, true)
			if err != nil {
				return err
			}
			if dev.platform == "android" {
				return deployAndroidSideload(ctx, opts, promptOpts, dev.android, &current, true)
			}
			return deployIOSSideload(ctx, opts, promptOpts, dev.ios, team, &current, true)
		},
	}
	update.passcode.bind(updateCmd.Flags(), t("commands.sideload.update.passcode"), t("flags.sideloadPasscodeType"))
	updateCmd.Flags().BoolVar(&update.nightly, "nightly", false, t("flags.nightly"))
	update.setup.bindAll(updateCmd.Flags())

	var setup sideloadFlags
	setupCmd := &cobra.Command{
		Use:   "setup",
		Short: t("commands.sideload.setup.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			ctx, opts := c.Context(), &setup
			opts.device, opts.team = device, team
			if err := validatePasscodeType(opts.passcode); err != nil {
				return err
			}
			promptOpts := opts.promptOptions()
			dev, _, current, err := findInstalledTarget(ctx, promptOpts, true)
			if err != nil {
				return err
			}
			passcode, err := passcodeOf(opts.passcode, dev.platform)
			if err != nil {
				return err
			}
			if passcode == nil && interactive(promptOpts) && !dev.virtual() {
				passcode, err = askPasscode(ctx, dev.platform)
				if err != nil {
					return err
				}
			}
			if dev.platform == "android" {
				return configureAndOpenAndroid(ctx, opts.setup, dev.android, passcode)
			}
			id := current.BundleIdentifier
			if err = prepareIOSDiskImage(ctx, dev.ios); err != nil {
				return err
			}
			if passcode != nil {
				if err = stepVoid(t("sideload.settingUpAutoUnlock"), false, func(func(string)) error {
					return setUpAutoUnlock(ctx, dev.ios, id, *passcode)
				}); err != nil {
					return err
				}
			}
			if !opts.setup.noSetupPair {
				if _, err = pairIOSApp(ctx, dev.ios, id, true); err != nil {
					return err
				}
			}
			return openConfiguredIOS(ctx, opts.setup, dev.ios, id, passcode, false)
		},
	}
	setup.passcode.bind(setupCmd.Flags(), t("commands.sideload.passcode"), t("flags.sideloadPasscodeType"))
	setup.setup.bindSteps(setupCmd.Flags())

	uninstallCmd := &cobra.Command{
		Use:   "uninstall",
		Short: t("commands.sideload.uninstall.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			promptOpts := promptOptions{device: device, team: team}
			cache := newInstalledAppCache()
			dev, err := selectTargetDevice(ctx, promptOpts, targetQuery{
				required:     true,
				virtual:      true,
				checkSupport: false,
				filter:       sideloadedDeviceFilter(cache, t("sideload.noneInstalled")),
			})
			if err != nil {
				return err
			}
			if dev.platform == "android" {
				current, err := locateAndroidInstallation(ctx, dev.android, cache)
				if err != nil {
					return err
				}
				if current == nil {
					return E.New(tr("sideload.notInstalled", vars{"device": dev.name()}))
				}
				if err = stepVoid(tr("sideload.removing", vars{"device": dev.name()}), false, func(func(string)) error {
					return uninstallAndroidApp(ctx, dev.android, current.BundleIdentifier)
				}); err != nil {
					return err
				}
				fmt.Println(tr("sideload.removed", vars{"build": appBuildText(*current), "device": dev.name()}))
				return nil
			}
			cache.mu.Lock()
			preloaded, hasPre := cache.ios[dev.ios.UDID]
			cache.mu.Unlock()
			team, current, err := locateIOSInstallation(ctx, promptOpts, dev.ios, false, preloaded, hasPre)
			if err != nil {
				return err
			}
			if current == nil {
				if team == "" {
					return E.New(tr("sideload.notInstalled", vars{"device": dev.name()}))
				}
				return E.New(tr("sideload.notInstalledByTeam", vars{"device": dev.name(), "team": team}))
			}
			if err = stepVoid(tr("sideload.removing", vars{"device": dev.name()}), false, func(func(string)) error {
				return iosUninstallApp(ctx, dev.ios, current.BundleIdentifier)
			}); err != nil {
				return err
			}
			fmt.Println(tr("sideload.removed", vars{"build": appBuildText(*current), "device": dev.name()}))
			return nil
		},
	}

	cmd.AddCommand(installCmd, updateCmd, setupCmd, uninstallCmd)
	return cmd
}
