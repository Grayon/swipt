package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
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
)

const (
	minimumAndroidSDKLevel = 34
	requiredAndroidABI     = "arm64-v8a"
	adbMdnsBrowseTimeout   = 1500 * time.Millisecond
	adbMdnsConnectTimeout  = 2000 * time.Millisecond
	adbProbeTimeout        = 3000 * time.Millisecond
	adbSetupPromptDelay    = 4000 * time.Millisecond
	adbSetupTimeout        = 75 * time.Second
	adbSetupRequestFile    = "/data/local/tmp/swipt-setup.json"
	adbSetupResultFile     = "/data/local/tmp/swipt-setup.done"
)

const androidIdentityProbe = `
avd=$(getprop ro.boot.qemu.avd_name)
if [ "$(getprop ro.boot.qemu)" = 1 ] && [ -n "$avd" ]; then
  echo "emulator:$avd"
  echo "$avd"
  echo 1
else
  getprop ro.serialno
  name=$(settings get global device_name 2>/dev/null)
  if [ -z "$name" ] || [ "$name" = null ]; then
    name=$(getprop ro.product.model)
  fi
  echo "$name"
  echo 0
fi
getprop ro.build.version.sdk
getprop ro.product.cpu.abilist64
`

var (
	adbLinePattern         = regexp.MustCompile(`^(\S+)\s+(device|unauthorized)(?:\s+(.*))?$`)
	adbModelPattern        = regexp.MustCompile(`(?:^|\s)model:(\S+)`)
	adbConnectedPattern    = regexp.MustCompile(`(?im)^(?:connected|already connected) to\b`)
	adbNoRoutePattern      = regexp.MustCompile(`(?i)\bNo route to host\b`)
	adbInstanceSerialRegex = regexp.MustCompile(`^adb-([^-]+)-`)
	adbMdnsServicesRegex   = regexp.MustCompile(`^(\S+)\s+_adb-tls-connect\._tcp\.?\s+(\S+)$`)
	adbVersionCodeRegex    = regexp.MustCompile(`\bversionCode=(\d+)\b`)
	adbVersionNameRegex    = regexp.MustCompile(`\bversionName=(\S+)\b`)

	adbBinaryPath = sync.OnceValue(func() string {
		exe := "adb"
		if runtime.GOOS == "windows" {
			exe = "adb.exe"
		}
		var candidates []string
		if envAdb := os.Getenv("ADB"); envAdb != "" {
			candidates = append(candidates, envAdb)
		}
		for dir := range strings.SplitSeq(os.Getenv("PATH"), string(os.PathListSeparator)) {
			if dir != "" {
				candidates = append(candidates, filepath.Join(dir, exe))
			}
		}
		home, _ := os.UserHomeDir()
		var sdkRoots []string
		if v := os.Getenv("ANDROID_HOME"); v != "" {
			sdkRoots = append(sdkRoots, v)
		}
		if v := os.Getenv("ANDROID_SDK_ROOT"); v != "" {
			sdkRoots = append(sdkRoots, v)
		}
		switch runtime.GOOS {
		case "darwin":
			sdkRoots = append(sdkRoots, filepath.Join(home, "Library", "Android", "sdk"))
		case "linux":
			sdkRoots = append(sdkRoots, filepath.Join(home, "Android", "Sdk"))
		case "windows":
			if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
				sdkRoots = append(sdkRoots, filepath.Join(localApp, "Android", "Sdk"))
			}
		}
		for _, root := range sdkRoots {
			candidates = append(candidates, filepath.Join(root, "platform-tools", exe))
		}
		if runtime.GOOS != "windows" {
			candidates = append(candidates, "/opt/homebrew/bin/adb", "/usr/local/bin/adb")
		}
		for _, candidate := range candidates {
			if isRegularFile(candidate) {
				return candidate
			}
		}
		return ""
	})
)

type androidDevice struct {
	name       string
	id         string
	serial     string
	authorized bool
	virtual    bool
	sdk        int
	abi        string
}

func adbAvailable() bool {
	return adbBinaryPath() != ""
}

func runAdb(ctx context.Context, args []string, input string, timeout time.Duration) (string, error) {
	file := adbBinaryPath()
	if file == "" {
		return "", E.New(t("sideload.noTools"))
	}
	runCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	cmd := exec.CommandContext(runCtx, file, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if timeout > 0 && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		sub := ""
		if len(args) > 0 {
			sub = args[0]
		}
		return "", E.New("adb ", sub, " timed out")
	}
	detail := strings.TrimSpace(stderr.String())
	if detail == "" {
		detail = strings.TrimSpace(stdout.String())
	}
	detail = strings.TrimSpace(strings.TrimPrefix(detail, "adb:"))
	if detail != "" {
		return "", E.New(detail)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
		return "", E.New("adb exited with ", strconv.Itoa(exitErr.ExitCode()))
	}
	return "", err
}

func runAdbOnSerial(ctx context.Context, serial string, args []string, input string, timeout time.Duration) (string, error) {
	return runAdb(ctx, append([]string{"-s", serial}, args...), input, timeout)
}

type rawAdbEntry struct {
	serial string
	state  string
	model  string
}

func parseAdbDevicesOutput(output string) []rawAdbEntry {
	var entries []rawAdbEntry
	for raw := range strings.SplitSeq(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		match := adbLinePattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		var model string
		if m := adbModelPattern.FindStringSubmatch(match[3]); m != nil {
			model = strings.ReplaceAll(m[1], "_", " ")
		}
		entries = append(entries, rawAdbEntry{
			serial: match[1],
			state:  match[2],
			model:  model,
		})
	}
	return entries
}

func matchesPreferredAndroid(dev androidDevice, preferred string) bool {
	return sameName(dev.serial, preferred) ||
		sameName(dev.id, preferred) ||
		sameName(labelName(dev.name), labelName(preferred))
}

func resolveAdbServiceEndpoint(ctx context.Context, svc discoveredService) string {
	if svc.port == 0 {
		return ""
	}
	var ipv4, ipv6 string
	for _, addr := range svc.addresses {
		if addr.Is4() && ipv4 == "" {
			ipv4 = addr.String()
		} else if addr.Is6() && !addr.IsLinkLocalUnicast() && ipv6 == "" {
			ipv6 = addr.String()
		}
	}
	address := ipv4
	if address == "" {
		address = ipv6
	}
	if address == "" && svc.host != "" {
		resolved, _ := resolveHost(ctx, svc.host)
		address = resolved
	}
	if address == "" {
		return ""
	}
	return net.JoinHostPort(address, strconv.Itoa(int(svc.port)))
}

func probeAndroidDevice(ctx context.Context, entry rawAdbEntry) (*androidDevice, error) {
	if entry.state == "unauthorized" {
		name := entry.model
		if name == "" {
			name = entry.serial
		}
		return &androidDevice{
			name:       name,
			id:         entry.serial,
			serial:     entry.serial,
			authorized: false,
			virtual:    strings.HasPrefix(entry.serial, "emulator-"),
		}, nil
	}
	output, err := runAdbOnSerial(ctx, entry.serial, []string{"shell", androidIdentityProbe}, "", adbProbeTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.Contains(entry.serial, ":") {
			_, _ = runAdb(ctx, []string{"disconnect", entry.serial}, "", adbMdnsConnectTimeout)
		}
		return nil, nil
	}
	lines := strings.Split(strings.ReplaceAll(output, "\r", ""), "\n")
	getLine := func(idx int) string {
		if idx < len(lines) {
			return strings.TrimSpace(lines[idx])
		}
		return ""
	}
	id := getLine(0)
	if id == "" {
		id = entry.serial
	}
	name := getLine(1)
	if name == "" {
		name = entry.model
	}
	if name == "" {
		name = entry.serial
	}
	sdk, _ := strconv.Atoi(getLine(3))
	return &androidDevice{
		name:       name,
		id:         id,
		serial:     entry.serial,
		authorized: true,
		virtual:    getLine(2) == "1",
		sdk:        sdk,
		abi:        getLine(4),
	}, nil
}

func preferAndroidTransport(current androidDevice, candidate androidDevice, preferredSerial string) androidDevice {
	if preferredSerial != "" {
		if sameName(candidate.serial, preferredSerial) {
			return candidate
		}
		if sameName(current.serial, preferredSerial) {
			return current
		}
	}
	if candidate.authorized != current.authorized {
		if candidate.authorized {
			return candidate
		}
		return current
	}
	currentUSB := !strings.Contains(current.serial, ":")
	candidateUSB := !strings.Contains(candidate.serial, ":")
	if candidateUSB && !currentUSB {
		return candidate
	}
	return current
}

func listAndroidDevices(ctx context.Context, preferredSerial string, virtual bool, onDevice func(androidDevice)) error {
	if !adbAvailable() {
		return nil
	}
	out, err := runAdb(ctx, []string{"devices", "-l"}, "", 0)
	if err != nil {
		return err
	}
	entries := parseAdbDevicesOutput(out)
	probed := make([]*androidDevice, len(entries))
	var wg sync.WaitGroup
	for i, entry := range entries {
		wg.Add(1)
		go func(idx int, e rawAdbEntry) {
			defer wg.Done()
			dev, _ := probeAndroidDevice(ctx, e)
			probed[idx] = dev
		}(i, entry)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	attached := make(map[string]bool)
	var orderedIDs []string
	byID := make(map[string]androidDevice)
	for _, dev := range probed {
		if dev == nil {
			continue
		}
		attached[dev.serial] = true
		if !virtual && dev.virtual {
			continue
		}
		if existing, exists := byID[dev.id]; exists {
			byID[dev.id] = preferAndroidTransport(existing, *dev, preferredSerial)
		} else {
			orderedIDs = append(orderedIDs, dev.id)
			byID[dev.id] = *dev
		}
	}
	emitted := make(map[string]bool, len(orderedIDs))
	matchedPreferred := false
	for _, id := range orderedIDs {
		dev := byID[id]
		emitted[id] = true
		onDevice(dev)
		if preferredSerial != "" && matchesPreferredAndroid(dev, preferredSerial) {
			matchedPreferred = true
		}
	}
	if ctx.Err() != nil || matchedPreferred {
		return ctx.Err()
	}

	canRestartServer := len(attached) == 0
	var stateMu sync.Mutex
	seenEndpoints := make(map[string]bool, len(attached))
	for serial := range attached {
		seenEndpoints[serial] = true
	}
	connectingSerials := make(map[string]bool)
	browseCtx, cancelBrowse := context.WithTimeout(ctx, adbMdnsBrowseTimeout)
	defer cancelBrowse()

	var restartOnce sync.Once
	var restartDone chan struct{}
	connectEndpoint := func(endpoint string) bool {
		attempt := func() (string, error) {
			return runAdb(ctx, []string{"connect", endpoint}, "", adbMdnsConnectTimeout)
		}
		text, connErr := attempt()
		if connErr != nil {
			if ctx.Err() != nil {
				return false
			}
			text = connErr.Error()
		}
		if adbConnectedPattern.MatchString(text) {
			return true
		}
		if runtime.GOOS == "darwin" && canRestartServer && adbNoRoutePattern.MatchString(text) {
			restartOnce.Do(func() {
				restartDone = make(chan struct{})
				go func() {
					defer close(restartDone)
					_, _ = runAdb(ctx, []string{"kill-server"}, "", adbMdnsConnectTimeout)
				}()
			})
			<-restartDone
			retryText, retryErr := attempt()
			return retryErr == nil && adbConnectedPattern.MatchString(retryText)
		}
		return false
	}

	var tasksWg sync.WaitGroup
	tryCandidate := func(endpoint string, hwSerial string) {
		stateMu.Lock()
		if seenEndpoints[endpoint] || ctx.Err() != nil || browseCtx.Err() != nil {
			stateMu.Unlock()
			return
		}
		wantsEndpoint := preferredSerial != "" && sameName(endpoint, preferredSerial)
		if !wantsEndpoint && hwSerial != "" && (attached[hwSerial] || emitted[hwSerial] || connectingSerials[hwSerial]) {
			stateMu.Unlock()
			return
		}
		seenEndpoints[endpoint] = true
		if hwSerial != "" {
			connectingSerials[hwSerial] = true
		}
		stateMu.Unlock()

		tasksWg.Go(func() {
			defer func() {
				if hwSerial != "" {
					stateMu.Lock()
					delete(connectingSerials, hwSerial)
					stateMu.Unlock()
				}
			}()
			if !connectEndpoint(endpoint) {
				return
			}
			devOut, devErr := runAdb(ctx, []string{"devices", "-l"}, "", 0)
			if devErr != nil {
				return
			}
			parsedEntries := parseAdbDevicesOutput(devOut)
			targetEntry := rawAdbEntry{serial: endpoint, state: "device"}
			for _, it := range parsedEntries {
				if it.serial == endpoint {
					targetEntry = it
					break
				}
			}
			dev, _ := probeAndroidDevice(ctx, targetEntry)
			if dev == nil || !virtual && dev.virtual {
				return
			}
			stateMu.Lock()
			if emitted[dev.id] {
				stateMu.Unlock()
				return
			}
			emitted[dev.id] = true
			attached[dev.serial] = true
			stateMu.Unlock()

			onDevice(*dev)
			if preferredSerial != "" && matchesPreferredAndroid(*dev, preferredSerial) {
				cancelBrowse()
			}
		})
	}

	tasksWg.Go(func() {
		mdnsOut, mdnsErr := runAdb(browseCtx, []string{"mdns", "services"}, "", adbMdnsBrowseTimeout)
		if mdnsErr != nil {
			return
		}
		for raw := range strings.SplitSeq(strings.ReplaceAll(mdnsOut, "\r\n", "\n"), "\n") {
			match := adbMdnsServicesRegex.FindStringSubmatch(strings.TrimSpace(raw))
			if match == nil {
				continue
			}
			var hw string
			if m := adbInstanceSerialRegex.FindStringSubmatch(match[1]); m != nil {
				hw = m[1]
			}
			tryCandidate(match[2], hw)
		}
	})

	browseServices(browseCtx, "adb-tls-connect", func(svc discoveredService) {
		hw := strings.TrimSpace(svc.txt["serial"])
		if hw == "" {
			if m := adbInstanceSerialRegex.FindStringSubmatch(svc.name); m != nil {
				hw = m[1]
			}
		}
		tasksWg.Go(func() {
			if ep := resolveAdbServiceEndpoint(browseCtx, svc); ep != "" {
				tryCandidate(ep, hw)
			}
		})
	})

	tasksWg.Wait()
	return ctx.Err()
}

func authorizeAndroidDevice(ctx context.Context, dev androidDevice) (androidDevice, error) {
	if dev.authorized {
		return dev, nil
	}
	if err := stepVoid(tr("sideload.allowDebugging", vars{"device": dev.name}), false, func(func(string)) error {
		_, err := runAdbOnSerial(ctx, dev.serial, []string{"wait-for-device"}, "", 0)
		return err
	}); err != nil {
		return androidDevice{}, err
	}
	authorized, err := probeAndroidDevice(ctx, rawAdbEntry{serial: dev.serial, state: "device", model: dev.name})
	if err != nil {
		return androidDevice{}, err
	}
	if authorized == nil {
		return androidDevice{}, E.New(tr("sideload.deviceNotFound", vars{"name": dev.name}))
	}
	return *authorized, nil
}

func checkAndroidSupported(dev androidDevice) error {
	var abis []string
	for part := range strings.SplitSeq(dev.abi, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			abis = append(abis, trimmed)
		}
	}
	if dev.sdk < minimumAndroidSDKLevel || !slices.Contains(abis, requiredAndroidABI) {
		abiText := dev.abi
		if abiText == "" {
			abiText = "32-bit"
		}
		return E.New(tr("sideload.androidUnsupported", vars{
			"device": dev.name,
			"sdk":    strconv.Itoa(dev.sdk),
			"abi":    abiText,
		}))
	}
	return nil
}

func androidSwiptApp(ctx context.Context, dev androidDevice) (*iosApplication, error) {
	if !dev.authorized {
		return nil, nil
	}
	dump, err := runAdbOnSerial(ctx, dev.serial, []string{"shell", "pm path " + swiptBundleID + " >/dev/null 2>&1 && dumpsys package " + swiptBundleID}, "", 0)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	mCode := adbVersionCodeRegex.FindStringSubmatch(dump)
	mName := adbVersionNameRegex.FindStringSubmatch(dump)
	if mCode == nil || mName == nil {
		return nil, nil
	}
	return &iosApplication{
		BundleIdentifier: swiptBundleID,
		Name:             "Swipt",
		Version:          mName[1],
		BundleVersion:    mCode[1],
	}, nil
}

func pullAndroidInstalledAPKs(ctx context.Context, dev androidDevice, directory string) []string {
	if !dev.authorized {
		return nil
	}
	out, err := runAdbOnSerial(ctx, dev.serial, []string{"shell", "pm path " + swiptBundleID}, "", adbProbeTimeout)
	if err != nil {
		return nil
	}
	var pulled []string
	index := 0
	for raw := range strings.SplitSeq(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		remote, ok := strings.CutPrefix(strings.TrimSpace(raw), "package:")
		if !ok || remote == "" {
			continue
		}
		local := filepath.Join(directory, fmt.Sprintf("installed-%d.apk", index))
		index++
		if _, pErr := runAdbOnSerial(ctx, dev.serial, []string{"pull", remote, local}, "", 0); pErr == nil && isRegularFile(local) {
			pulled = append(pulled, local)
		}
	}
	return pulled
}

func installAndroidAPK(ctx context.Context, dev androidDevice, apk string, downgrade bool) error {
	args := []string{"install", "-r"}
	if downgrade {
		args = append(args, "-d")
	}
	args = append(args, apk)
	_, err := runAdbOnSerial(ctx, dev.serial, args, "", 0)
	if err != nil && strings.Contains(err.Error(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE") {
		return E.New(tr("sideload.differentSignature", vars{"device": dev.name}))
	}
	return err
}

func uninstallAndroidApp(ctx context.Context, dev androidDevice, id string) error {
	if _, err := runAdbOnSerial(ctx, dev.serial, []string{"uninstall", id}, "", 0); err != nil {
		return err
	}
	escaped := strings.ReplaceAll(id, ".", `\.`)
	_, _ = runAdbOnSerial(ctx, dev.serial, []string{"shell", fmt.Sprintf("pkill -f '^%s:core$'; rm -rf /data/local/tmp/swipt %s %s", escaped, adbSetupRequestFile, adbSetupResultFile)}, "", 0)
	return nil
}

func launchAndroidApp(ctx context.Context, dev androidDevice) error {
	_, err := runAdbOnSerial(ctx, dev.serial, []string{
		"shell",
		"input keyevent KEYCODE_WAKEUP >/dev/null 2>&1; wm dismiss-keyguard >/dev/null 2>&1; am start -W -n " + swiptBundleID + "/.app.MainActivity >/dev/null",
	}, "", 0)
	return err
}

func prepareAndroidPrivilegeScript(virtual bool) string {
	virtualBlock := ""
	if virtual {
		virtualBlock = "if command -v su >/dev/null 2>&1; then\n  echo Root\n  exit 0\nfi"
	}
	return fmt.Sprintf(`
rm -f %s %s
pid=$(pidof shizuku_server 2>/dev/null | awk '{print $1}')
if [ -n "$pid" ]; then
  uid=$(stat -c %%u "/proc/$pid" 2>/dev/null)
  if [ "$uid" = 0 ]; then
    echo Root
  else
    echo Shizuku
  fi
  exit 0
fi
%s
apk=$(pm path moe.shizuku.privileged.api 2>/dev/null | sed -n 's/^package://p' | head -n 1)
if [ -n "$apk" ]; then
  starter="$(dirname "$apk")/lib/arm64/libshizuku.so"
  if [ -x "$starter" ]; then
    "$starter" >/dev/null 2>&1 </dev/null &
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      if pidof shizuku_server >/dev/null 2>&1; then
        echo Shizuku
        exit 0
      fi
      sleep 0.1
    done
  fi
fi
if command -v su >/dev/null 2>&1; then
  echo Root
elif [ -n "$apk" ]; then
  echo Shizuku
else
  echo None
fi
`, adbSetupResultFile, adbSetupRequestFile, virtualBlock)
}

type androidSetupOutcome struct {
	ready         bool
	port          int
	authenticates bool
}

func setupAndroidApp(ctx context.Context, dev androidDevice, passcode *passcodeConfig, publishLocalNetwork bool, onWaitingPrivilege func(string)) (androidSetupOutcome, error) {
	detectedOut, err := runAdbOnSerial(ctx, dev.serial, []string{"shell", prepareAndroidPrivilegeScript(dev.virtual)}, "", 0)
	if err != nil {
		return androidSetupOutcome{}, err
	}
	fields := strings.Fields(detectedOut)
	mode := "None"
	if len(fields) > 0 {
		last := fields[len(fields)-1]
		if last == "Root" || last == "Shizuku" {
			mode = last
		}
	}
	token := randomToken()
	payloadMap := map[string]any{
		"id":           token,
		"localNetwork": publishLocalNetwork,
	}
	if passcode != nil {
		payloadMap["unlockType"] = passcode.Type
		payloadMap["unlockPasscode"] = passcode.Passcode
	} else if dev.virtual {
		payloadMap["unlockType"] = "none"
		payloadMap["unlockIfUnset"] = true
	}
	payloadBytes, err := json.Marshal(payloadMap)
	if err != nil {
		return androidSetupOutcome{}, err
	}
	if _, err = runAdbOnSerial(ctx, dev.serial, []string{"shell", "umask 077 && cat > " + adbSetupRequestFile}, string(payloadBytes), 0); err != nil {
		return androidSetupOutcome{}, err
	}
	privilegeArg := ""
	if mode != "None" {
		privilegeArg = " --es io.nekohasekai.swipt.PRIVILEGE " + mode
	}
	if _, err = runAdbOnSerial(ctx, dev.serial, []string{
		"shell",
		fmt.Sprintf("input keyevent KEYCODE_WAKEUP >/dev/null 2>&1; wm dismiss-keyguard >/dev/null 2>&1; am start -W -n %s/.app.MainActivity --es io.nekohasekai.swipt.SETUP %s%s >/dev/null", swiptBundleID, token, privilegeArg),
	}, "", 0); err != nil {
		return androidSetupOutcome{}, err
	}
	if mode == "None" {
		return androidSetupOutcome{ready: false}, nil
	}

	promptTimer := time.AfterFunc(adbSetupPromptDelay, func() {
		onWaitingPrivilege(mode)
	})
	defer promptTimer.Stop()

	deadline := time.Now().Add(adbSetupTimeout)
	for time.Now().Before(deadline) {
		remainingSeconds := max(1, int(math.Ceil(time.Until(deadline).Seconds())))
		script := fmt.Sprintf("for _ in $(seq 1 %d); do if [ -f %s ]; then cat %s; rm -f %s; exit 0; fi; sleep 0.1; done; exit 1", remainingSeconds*10, adbSetupResultFile, adbSetupResultFile, adbSetupResultFile)
		out, waitErr := runAdbOnSerial(ctx, dev.serial, []string{"shell", script}, "", time.Duration(remainingSeconds)*time.Second+2*time.Second)
		if waitErr != nil {
			if ctx.Err() != nil {
				return androidSetupOutcome{}, ctx.Err()
			}
			break
		}
		var res struct {
			ID            string `json:"id"`
			Port          int    `json:"port"`
			Authenticates bool   `json:"authenticates"`
			Error         string `json:"error"`
		}
		if err = json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil {
			return androidSetupOutcome{}, err
		}
		if res.ID != token {
			continue
		}
		if res.Error != "" {
			return androidSetupOutcome{}, E.New(res.Error)
		}
		return androidSetupOutcome{
			ready:         true,
			port:          res.Port,
			authenticates: res.Authenticates,
		}, nil
	}
	if mode == "Root" {
		return androidSetupOutcome{}, E.New(tr("sideload.allowRoot", vars{"device": dev.name}))
	}
	return androidSetupOutcome{}, E.New(tr("sideload.allowShizuku", vars{"device": dev.name}))
}

func forwardAndroidPort(ctx context.Context, dev androidDevice, port int) error {
	spec := fmt.Sprintf("tcp:%d", port)
	_, err := runAdbOnSerial(ctx, dev.serial, []string{"forward", spec, spec}, "", 0)
	return err
}
