package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
)

const (
	driverCrashLogLimit   = 64 * 1024
	driverAutoSelectGrace = 50 * time.Millisecond

	driverErrDeviceNotListed = "device_not_listed"
	driverErrLocked          = "locked"
	driverErrUntrusted       = "untrusted"
)

type driverFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type driverError struct {
	code    string
	message string
}

func (e *driverError) Error() string {
	return e.message
}

func newDriverError(f driverFailure) *driverError {
	msg := f.Message
	switch f.Code {
	case "usbmuxd_unavailable":
		switch runtime.GOOS {
		case "linux":
			msg = t("driver.usbmuxdMissing") + " (" + f.Message + ")"
		case "windows":
			msg = t("driver.appleMobileDeviceServiceMissing") + " (" + f.Message + ")"
		}
	case "driver_running":
		msg = t("driver.alreadyRunning")
	}
	return &driverError{code: f.Code, message: msg}
}

func failedWithDriverCode(err error, code string) (*driverError, bool) {
	var de *driverError
	if errors.As(err, &de) && de.code == code {
		return de, true
	}
	return nil, false
}

func packageSearchRoots() []string {
	var roots []string
	add := func(dir string) {
		if dir != "" && !slices.Contains(roots, dir) {
			roots = append(roots, dir)
		}
	}
	if exe, err := os.Executable(); err == nil {
		add(filepath.Dir(exe))
		if resolved, symErr := filepath.EvalSymlinks(exe); symErr == nil {
			add(filepath.Dir(resolved))
		}
	}
	if len(os.Args) > 0 {
		if argPath, err := exec.LookPath(os.Args[0]); err == nil {
			if absArg, absErr := filepath.Abs(argPath); absErr == nil {
				add(filepath.Dir(absArg))
			}
		}
	}
	if wd, err := os.Getwd(); err == nil {
		add(wd)
	}
	return roots
}

func packageCandidates(dir string, parts []string) []string {
	candidates := []string{
		filepath.Join(append([]string{dir, "node_modules"}, parts...)...),
	}
	if len(parts) == 2 && strings.HasPrefix(parts[0], "@") {
		candidates = append(candidates,
			filepath.Join(dir, "..", parts[1]),
			filepath.Join(dir, "..", "..", parts[0], parts[1]),
		)
	} else if len(parts) == 1 {
		candidates = append(candidates, filepath.Join(dir, "..", parts[0]))
	}
	return candidates
}

func findNodeModulePackage(pkgName string) string {
	parts := strings.Split(pkgName, "/")
	for _, start := range packageSearchRoots() {
		dir := start
		for range 8 {
			candidates := packageCandidates(dir, parts)
			if cliDir, err := filepath.EvalSymlinks(filepath.Join(dir, "node_modules", "@swipt", "cli")); err == nil {
				candidates = append(candidates, packageCandidates(cliDir, parts)...)
			}
			for _, candidate := range candidates {
				if info, err := os.Stat(filepath.Join(candidate, "package.json")); err == nil && !info.IsDir() {
					return candidate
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
}

func driverExecutableName() string {
	if runtime.GOOS == "windows" {
		return "swipt-driver.exe"
	}
	return "swipt-driver"
}

func driverBinaryPath() string {
	exeName := driverExecutableName()
	if checkout := checkoutDirectory(); checkout != "" {
		return filepath.Join(checkout, "build", "driver", targetName(), exeName)
	}
	if exeDir := executableDirectory(); exeDir != "" {
		sibling := filepath.Join(exeDir, exeName)
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			return sibling
		}
	}
	if pkgDir := findNodeModulePackage("@swipt/driver-" + targetName()); pkgDir != "" {
		return filepath.Join(pkgDir, exeName)
	}
	return ""
}

func driverAvailable() bool {
	file := driverBinaryPath()
	if file == "" {
		return false
	}
	info, err := os.Stat(file)
	return err == nil && !info.IsDir()
}

func diskImageDirectory() (string, error) {
	if checkout := checkoutDirectory(); checkout != "" {
		dir := filepath.Join(checkout, "Swipt", "Resources", "DeveloperDiskImage")
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, nil
		}
	}
	if pkgDir := findNodeModulePackage("@swipt/developer-disk-image"); pkgDir != "" {
		return pkgDir, nil
	}
	return "", E.New("@swipt/developer-disk-image is not installed")
}

func randomToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type driverLine struct {
	hasResult bool
	result    json.RawMessage
	failure   *driverFailure
}

type driverProcess struct {
	first      chan driverLine
	done       chan struct{}
	exitErr    error
	lastResult json.RawMessage
	stop       func()
	forwardMu  sync.Mutex
	stderrDst  io.Writer
}

func (p *driverProcess) forwardStderr(w io.Writer) {
	p.forwardMu.Lock()
	p.stderrDst = w
	p.forwardMu.Unlock()
}

func (p *driverProcess) wait() error {
	<-p.done
	return p.exitErr
}

func startDriver(ctx context.Context, args []string, input any, onResult func(json.RawMessage)) (*driverProcess, error) {
	file := driverBinaryPath()
	if file == "" || !isRegularFile(file) {
		if checkoutDirectory() != "" {
			return nil, E.New(file, ` is missing; build it with "make driver".`)
		}
		return nil, E.New(t("driver.missing"))
	}
	cmd := exec.Command(file, args...)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		if runtime.GOOS == "linux" && errors.Is(err, os.ErrNotExist) {
			return nil, E.New("swipt-driver requires glibc on Linux (", err.Error(), ")")
		}
		return nil, err
	}

	var stopOnce sync.Once
	stopped := false
	var stateMu sync.Mutex
	stop := func() {
		stopOnce.Do(func() {
			stateMu.Lock()
			stopped = true
			stateMu.Unlock()
			_ = stdinPipe.Close()
		})
	}
	if input != nil {
		encoded, encErr := json.Marshal(input)
		if encErr == nil {
			_, _ = stdinPipe.Write(append(encoded, '\n'))
		}
	}
	stopCancel := context.AfterFunc(ctx, stop)

	var logMu sync.Mutex
	var logs string
	stderrDone := make(chan struct{})
	proc := &driverProcess{
		first: make(chan driverLine, 1),
		done:  make(chan struct{}),
		stop:  stop,
	}
	go func() {
		defer close(stderrDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := stderrPipe.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				logMu.Lock()
				logs += chunk
				if len(logs) > driverCrashLogLimit {
					logs = logs[len(logs)-driverCrashLogLimit:]
				}
				logMu.Unlock()
				proc.forwardMu.Lock()
				dst := proc.stderrDst
				proc.forwardMu.Unlock()
				if dst != nil {
					_, _ = dst.Write(buf[:n])
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	var firstOnce sync.Once
	sendFirst := func(line driverLine) {
		firstOnce.Do(func() {
			proc.first <- line
			close(proc.first)
		})
	}

	go func() {
		var last *driverLine
		scanner := bufio.NewScanner(stdoutPipe)
		scanner.Buffer(make([]byte, 64*1024), 16<<20)
		for scanner.Scan() {
			raw := scanner.Bytes()
			var envelope struct {
				Result json.RawMessage `json:"result"`
				Error  *driverFailure  `json:"error"`
			}
			var parsed driverLine
			if err := json.Unmarshal(raw, &envelope); err != nil {
				parsed = driverLine{failure: &driverFailure{Message: string(raw)}}
			} else if envelope.Error != nil {
				parsed = driverLine{failure: envelope.Error}
			} else {
				parsed = driverLine{hasResult: true, result: slices.Clone(envelope.Result)}
			}
			last = &parsed
			sendFirst(parsed)
			if parsed.hasResult {
				stateMu.Lock()
				proc.lastResult = parsed.result
				stateMu.Unlock()
				if onResult != nil {
					onResult(parsed.result)
				}
			}
		}
		<-stderrDone
		waitErr := cmd.Wait()
		stopCancel()
		_ = stdinPipe.Close()
		closeFirst := driverLine{}
		sendFirst(closeFirst)

		stateMu.Lock()
		wasStopped := stopped
		stateMu.Unlock()

		switch {
		case last != nil && last.failure != nil:
			proc.exitErr = newDriverError(*last.failure)
		case ctx.Err() != nil:
			proc.exitErr = ctx.Err()
		case waitErr == nil || wasStopped:
		default:
			logMu.Lock()
			trimmed := strings.TrimSpace(logs)
			logMu.Unlock()
			exitDesc := waitErr.Error()
			if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
				exitDesc = exitErr.String()
				if code := exitErr.ExitCode(); code >= 0 {
					exitDesc = strconv.Itoa(code)
				}
			}
			if trimmed != "" {
				proc.exitErr = E.New("swipt-driver exited with ", exitDesc, ":\n", trimmed)
			} else {
				proc.exitErr = E.New("swipt-driver exited with ", exitDesc)
			}
		}
		close(proc.done)
	}()

	return proc, nil
}

func runDriver[Result any](ctx context.Context, args []string, input any, onResult func(json.RawMessage)) (Result, error) {
	var zero Result
	proc, err := startDriver(ctx, args, input, onResult)
	if err != nil {
		return zero, err
	}
	if err = proc.wait(); err != nil {
		return zero, err
	}
	if len(proc.lastResult) == 0 || string(proc.lastResult) == "null" {
		return zero, nil
	}
	var out Result
	if err = json.Unmarshal(proc.lastResult, &out); err != nil {
		return zero, err
	}
	return out, nil
}

type iosDevice struct {
	Name    string `json:"name"`
	UDID    string `json:"udid"`
	Paired  bool   `json:"paired"`
	Virtual bool   `json:"virtual"`
}

type iosApplication struct {
	BundleIdentifier string `json:"bundleIdentifier"`
	Name             string `json:"name"`
	Version          string `json:"version"`
	BundleVersion    string `json:"bundleVersion"`
}

type iosProfile struct {
	Name           string `json:"name"`
	UUID           string `json:"uuid"`
	TeamIdentifier string `json:"teamIdentifier"`
	CreationDate   string `json:"creationDate"`
	ExpirationDate string `json:"expirationDate"`
}

type driverServingInfo struct {
	Device  string         `json:"device"`
	UDID    string         `json:"udid"`
	API     string         `json:"api"`
	MCP     string         `json:"mcp"`
	Network string         `json:"network"`
	Local   parsedEndpoint `json:"-"`
}

type runningDriverHandle struct {
	proc *driverProcess
}

func serveDriverProcess(ctx context.Context, udid string, passcode *passcodeConfig, token string, localNetwork bool) (*runningDriverHandle, error) {
	diskImg, err := diskImageDirectory()
	if err != nil {
		return nil, err
	}
	args := []string{"-d", udid, "--disk-image", diskImg, "--secrets-stdin"}
	if passcode != nil {
		args = append(args, "--passcode-type", passcode.Type)
	}
	if localNetwork {
		args = append(args, "--local-network")
	}
	secrets := map[string]any{"token": token}
	if passcode != nil {
		secrets["passcode"] = passcode.Passcode
	}
	proc, err := startDriver(ctx, args, secrets, nil)
	if err != nil {
		return nil, err
	}
	return &runningDriverHandle{proc: proc}, nil
}

func (h *runningDriverHandle) waitServing(ctx context.Context, token string) (driverServingInfo, error) {
	line, ok := <-h.proc.first
	if !ok || !line.hasResult {
		if exitErr := h.proc.wait(); exitErr != nil {
			return driverServingInfo{}, exitErr
		}
		if ctx.Err() != nil {
			return driverServingInfo{}, ctx.Err()
		}
		return driverServingInfo{}, E.New("swipt-driver stopped before serving")
	}
	var info driverServingInfo
	if err := json.Unmarshal(line.result, &info); err != nil {
		return driverServingInfo{}, err
	}
	parsedAPI, err := url.Parse(info.API)
	if err != nil {
		return driverServingInfo{}, err
	}
	port := parsedAPI.Port()
	localOrigin := parsedAPI.Scheme + "://127.0.0.1"
	if port != "" {
		localOrigin += ":" + port
	}
	info.Local = parsedEndpoint{url: localOrigin, token: token}
	return info, nil
}

func (h *runningDriverHandle) stopAndWait() {
	h.proc.stop()
	_ = h.proc.wait()
}

func listIOSDevices(ctx context.Context, virtual bool, onDevice func(iosDevice)) error {
	_, err := runDriver[struct{}](ctx, []string{"device", "list"}, nil, func(raw json.RawMessage) {
		var dev iosDevice
		if json.Unmarshal(raw, &dev) != nil {
			return
		}
		if !virtual && dev.Virtual {
			return
		}
		if dev.Name == "" {
			dev.Name = dev.UDID
		}
		onDevice(dev)
	})
	return err
}

func onIOSDevice[Result any](ctx context.Context, device iosDevice, subcommand string, args []string, input any) (Result, error) {
	fullArgs := append([]string{"device", subcommand, "-d", device.UDID}, args...)
	return runDriver[Result](ctx, fullArgs, input, nil)
}

func onIOSDeviceVoid(ctx context.Context, device iosDevice, subcommand string, args []string, input any) error {
	_, err := onIOSDevice[struct{}](ctx, device, subcommand, args, input)
	return err
}

func trustIOSDevice(ctx context.Context, device iosDevice) (iosDevice, error) {
	if !device.Paired {
		msg := tr("driver.trustPrompt", vars{"device": device.Name})
		if device.Virtual {
			msg = tr("driver.pairing", vars{"device": device.Name})
		}
		if err := stepVoid(msg, device.Virtual, func(func(string)) error {
			return onIOSDeviceVoid(ctx, device, "trust", nil, nil)
		}); err != nil {
			return iosDevice{}, err
		}
		device.Paired = true
	}
	return device, nil
}

func findIOSDevice(ctx context.Context, opts promptOptions, required bool, virtual bool) (iosDevice, error) {
	given := opts.device
	searchCtx, cancelSearch := context.WithCancel(ctx)
	defer cancelSearch()

	if given != "" || !interactive(opts) {
		var devices []iosDevice
		err := stepVoid(t("driver.lookingForDevices"), true, func(func(string)) error {
			stoppedEarly := false
			listErr := listIOSDevices(searchCtx, virtual, func(dev iosDevice) {
				devices = append(devices, dev)
				if given != "" && sameName(dev.UDID, given) {
					stoppedEarly = true
					cancelSearch()
				}
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if stoppedEarly {
				return nil
			}
			return listErr
		})
		if err != nil {
			return iosDevice{}, err
		}
		if given != "" {
			if dev := common.Find(devices, func(dev iosDevice) bool { return sameName(dev.UDID, given) }); dev.UDID != "" {
				return dev, nil
			}
		}
		matches := devices
		if given != "" {
			matches = common.Filter(devices, func(dev iosDevice) bool {
				return sameName(labelName(dev.Name), labelName(given))
			})
		}
		if (given != "" || !required) && len(matches) == 1 {
			return matches[0], nil
		}
		if len(devices) == 0 {
			return iosDevice{}, E.New(t("driver.noDevice"))
		}
		var reason string
		switch {
		case given == "":
			reason = t("driver.chooseDeviceHint")
		case len(matches) == 0:
			reason = tr("driver.nameNotFound", vars{"name": given})
		default:
			reason = tr("driver.ambiguousName", vars{"name": given})
		}
		lines := common.Map(devices, func(dev iosDevice) string {
			return "  " + dev.Name + "  " + dev.UDID
		})
		return iosDevice{}, E.New(tr("driver.connectedDevices", vars{"reason": reason}), "\n", strings.Join(lines, "\n"))
	}

	var mu sync.Mutex
	var devices []iosDevice
	var choices []choice[iosDevice]
	listeners := make(map[int]func())
	nextID := 0
	listing := true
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
			empty := len(choices) == 0
			isReady := ready()
			mu.Unlock()
			if fail != nil && empty {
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

	go func() {
		err := listIOSDevices(searchCtx, virtual, func(dev iosDevice) {
			mu.Lock()
			devices = append(devices, dev)
			choices = append(choices, choice[iosDevice]{
				key:   dev.UDID,
				name:  dev.Name + "  " + dev.UDID,
				short: dev.Name,
				value: dev,
			})
			mu.Unlock()
			notify()
		})
		mu.Lock()
		listing = false
		if err != nil && searchCtx.Err() == nil {
			failure = err
		}
		mu.Unlock()
		notify()
	}()

	settleAutoSelect := func() error {
		mu.Lock()
		skip := required || len(choices) != 1 || !listing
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
			return elapsed || len(choices) > 1 || !listing
		})
	}

	if err := stepVoid(t("driver.lookingForDevices"), true, func(func(string)) error {
		if err := waitFor(func() bool { return len(choices) > 0 || !listing }); err != nil {
			return err
		}
		return settleAutoSelect()
	}); err != nil {
		return iosDevice{}, err
	}

	mu.Lock()
	choiceCount := len(choices)
	stillListing := listing
	var firstChoice iosDevice
	if choiceCount == 1 {
		firstChoice = choices[0].value
	}
	mu.Unlock()

	if choiceCount == 0 {
		return iosDevice{}, E.New(t("driver.noDevice"))
	}
	if !required && !stillListing && choiceCount == 1 {
		return firstChoice, nil
	}
	return selectStream(ctx, t("driver.chooseDevice"), choiceStream[iosDevice]{
		current: func() choiceSnapshot[iosDevice] {
			mu.Lock()
			defer mu.Unlock()
			loading := ""
			if listing {
				loading = t("driver.lookingForDevices")
			}
			return choiceSnapshot[iosDevice]{
				choices:    slices.Clone(choices),
				loading:    loading,
				autoSelect: !required,
			}
		},
		subscribe: subscribe,
	})
}

func trustedIOSDevice(ctx context.Context, opts promptOptions, required bool, virtual bool) (iosDevice, error) {
	dev, err := findIOSDevice(ctx, opts, required, virtual)
	if err != nil {
		return iosDevice{}, err
	}
	return trustIOSDevice(ctx, dev)
}

func iosApps(ctx context.Context, dev iosDevice) ([]iosApplication, error) {
	return onIOSDevice[[]iosApplication](ctx, dev, "apps", nil, nil)
}

func iosAppRunning(ctx context.Context, dev iosDevice, id string) (bool, error) {
	return onIOSDevice[bool](ctx, dev, "running", []string{id}, nil)
}

func iosInstallApp(ctx context.Context, dev iosDevice, appPath string, id string) error {
	return onIOSDeviceVoid(ctx, dev, "install", []string{appPath, id}, nil)
}

func iosUninstallApp(ctx context.Context, dev iosDevice, id string) error {
	return onIOSDeviceVoid(ctx, dev, "uninstall", []string{id}, nil)
}

func iosLaunchApp(ctx context.Context, dev iosDevice, id string, args []string) error {
	cmdArgs := append([]string{id, "--"}, args...)
	return onIOSDeviceVoid(ctx, dev, "launch", cmdArgs, nil)
}

func iosOpenSettings(ctx context.Context, dev iosDevice, settingsURL string) error {
	return onIOSDeviceVoid(ctx, dev, "launch", []string{"--payload-url", settingsURL, "com.apple.Preferences"}, nil)
}

func iosTerminateApp(ctx context.Context, dev iosDevice, id string) error {
	return onIOSDeviceVoid(ctx, dev, "terminate", []string{id}, nil)
}

func iosConfigureVirtual(ctx context.Context, dev iosDevice, id string, name string) error {
	return onIOSDeviceVoid(ctx, dev, "configure", []string{id, name}, nil)
}

func iosPairApp(ctx context.Context, dev iosDevice, id string, file string) error {
	return onIOSDeviceVoid(ctx, dev, "pair", []string{id, file}, nil)
}

func iosContainerHasFile(ctx context.Context, dev iosDevice, id string, file string) (bool, error) {
	return onIOSDevice[bool](ctx, dev, "has", []string{id, file}, nil)
}

func iosContainerSQL(ctx context.Context, dev iosDevice, id string, file string, statements string, query bool) ([]map[string]any, error) {
	args := []string{id, file}
	if query {
		args = append(args, "--query")
	}
	return onIOSDevice[[]map[string]any](ctx, dev, "sqlite", args, statements)
}

func iosProvisioningProfiles(ctx context.Context, dev iosDevice) ([]iosProfile, error) {
	return onIOSDevice[[]iosProfile](ctx, dev, "profiles", nil, nil)
}

func iosMountDiskImage(ctx context.Context, dev iosDevice) error {
	diskImg, err := diskImageDirectory()
	if err != nil {
		return err
	}
	return onIOSDeviceVoid(ctx, dev, "mount", []string{"--disk-image", diskImg}, nil)
}

func iosWaitForDevice(ctx context.Context, dev iosDevice) error {
	if err := onIOSDeviceVoid(ctx, dev, "wait", nil, nil); err != nil {
		return err
	}
	return ctx.Err()
}
