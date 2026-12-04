package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/atomicfile"
	"github.com/swipt-automation/swipt/internal/proto"

	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	browseLimit  = 1500 * time.Millisecond
	publishLimit = 10 * time.Second
	answerLimit  = 5 * time.Second
	stopLimit    = 10 * time.Second
)

type parsedEndpoint struct {
	url   string
	token string
}

type publishedService struct {
	name          string
	url           string
	authenticates bool
	udid          string
}

func devicesStorePath() string {
	return filepath.Join(configDirectory(), "devices.json")
}

func loadStoredDevices() (map[string]string, error) {
	content, err := os.ReadFile(devicesStorePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	var stored map[string]string
	if err = json.Unmarshal(content, &stored); err != nil {
		return nil, err
	}
	if stored == nil {
		stored = map[string]string{}
	}
	return stored, nil
}

func saveStoredDevices(stored map[string]string) error {
	path := devicesStorePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(encoded, '\n'), 0o600)
}

func labelName(name string) string {
	cleaned := strings.NewReplacer("'", "", "’", "").Replace(name)
	var buf strings.Builder
	for _, r := range cleaned {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			buf.WriteRune(r)
		} else {
			buf.WriteByte('-')
		}
	}
	var parts []string
	for part := range strings.SplitSeq(buf.String(), "-") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	slug := strings.Join(parts, "-")
	if slug == "" {
		return name
	}
	return slug
}

func sameName(a string, b string) bool {
	return strings.EqualFold(a, b)
}

func findStoredName(stored map[string]string, name string) (string, bool) {
	for key := range stored {
		if sameName(key, name) {
			return key, true
		}
	}
	return "", false
}

func parseEndpointURL(text string) (parsedEndpoint, error) {
	candidate := text
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil {
		return parsedEndpoint{}, usageError(tr("connection.invalidURL", vars{"text": text}))
	}
	if parsed.Hostname() == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return parsedEndpoint{}, usageError(tr("connection.unsupportedURL", vars{"text": text}))
	}
	var token string
	if parsed.User != nil {
		rawUser := parsed.User.Username()
		if decoded, decErr := url.PathUnescape(rawUser); decErr == nil {
			token = decoded
		} else {
			token = rawUser
		}
	}
	cleanPath := strings.TrimRight(parsed.EscapedPath(), "/")
	return parsedEndpoint{
		url:   parsed.Scheme + "://" + parsed.Host + cleanPath,
		token: token,
	}, nil
}

func formatPublishedHostPort(host string, port uint16) string {
	clean := strings.ToLower(strings.TrimSuffix(host, "."))
	if strings.Contains(clean, ":") {
		return fmt.Sprintf("http://[%s]:%d", clean, port)
	}
	return fmt.Sprintf("http://%s:%d", clean, port)
}

func browseSwipt(ctx context.Context, limit time.Duration, until func([]publishedService) bool) ([]publishedService, error) {
	browseCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	seen := make(map[string]bool)
	var out []publishedService
	browseServices(browseCtx, "swipt", func(svc discoveredService) {
		if svc.host == "" || seen[svc.name] {
			return
		}
		seen[svc.name] = true
		out = append(out, publishedService{
			name:          labelName(svc.name),
			url:           formatPublishedHostPort(svc.host, svc.port),
			authenticates: svc.txt["auth"] == "1",
			udid:          svc.txt["udid"],
		})
		if until != nil && until(out) {
			cancel()
		}
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, nil
}

func findPublished(ctx context.Context, name string) (*publishedService, error) {
	wanted := labelName(name)
	matches := func(svc publishedService) bool {
		return sameName(svc.name, wanted)
	}
	found, err := browseSwipt(ctx, publishLimit, func(list []publishedService) bool {
		return slices.ContainsFunc(list, matches)
	})
	if err != nil {
		return nil, err
	}
	for i := range found {
		if matches(found[i]) {
			return &found[i], nil
		}
	}
	return nil, nil
}

func findDriver(ctx context.Context, udid string) (*publishedService, error) {
	serves := func(svc publishedService) bool {
		return svc.udid != "" && sameName(svc.udid, udid)
	}
	found, err := browseSwipt(ctx, browseLimit, func(list []publishedService) bool {
		return slices.ContainsFunc(list, serves)
	})
	if err != nil {
		return nil, err
	}
	for i := range found {
		if serves(found[i]) {
			return &found[i], nil
		}
	}
	return nil, nil
}

func stopDriver(ctx context.Context, rawURL string) error {
	deadlineCtx, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()

	notStopped := func() error {
		parsed, _ := url.Parse(rawURL)
		host := rawURL
		if parsed != nil && parsed.Hostname() != "" {
			host = parsed.Hostname()
		}
		return E.New(tr("connection.driverNotStopped", vars{"computer": host}))
	}

	resolved, err := locateURL(deadlineCtx, rawURL)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return notStopped()
	}
	parsed, err := url.Parse(resolved)
	if err != nil {
		return notStopped()
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		if parsed.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(deadlineCtx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return notStopped()
	}
	defer conn.Close()
	stopConn := context.AfterFunc(deadlineCtx, func() {
		_ = conn.Close()
	})
	defer stopConn()

	if _, err = fmt.Fprintf(conn, "HEAD / HTTP/1.1\r\nHost: %s\r\n\r\n", parsed.Host); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return notStopped()
	}
	var headBuf []byte
	tmp := make([]byte, 1024)
	for !bytes.Contains(headBuf, []byte("\r\n\r\n")) {
		n, readErr := conn.Read(tmp)
		if n > 0 {
			headBuf = append(headBuf, tmp[:n]...)
		}
		if readErr != nil {
			break
		}
	}
	_, err = invokeUnary[emptypb.Empty](deadlineCtx, newClient(parsedEndpoint{url: resolved}), "/swipt.SystemService/Shutdown", &emptypb.Empty{})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return notStopped()
	}
	_, _ = io.Copy(io.Discard, conn)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func rememberDiscovered(stored map[string]string, found []publishedService) bool {
	changed := false
	for _, it := range found {
		if it.authenticates {
			continue
		}
		name, exists := findStoredName(stored, it.name)
		if !exists {
			stored[it.name] = it.url
			changed = true
			continue
		}
		current, parseErr := parseEndpointURL(stored[name])
		if parseErr != nil {
			continue
		}
		parsedCurrent, urlErr := url.Parse(current.url)
		if urlErr == nil && current.token == "" && current.url != it.url && strings.HasSuffix(strings.ToLower(parsedCurrent.Hostname()), ".local") {
			stored[name] = it.url
			changed = true
		}
	}
	return changed
}

func discoverDevices(ctx context.Context, stored map[string]string, until func([]publishedService) bool) ([]publishedService, error) {
	found, err := browseSwipt(ctx, browseLimit, until)
	if err != nil {
		return nil, err
	}
	if rememberDiscovered(stored, found) {
		if saveErr := saveStoredDevices(stored); saveErr != nil {
			return nil, saveErr
		}
	}
	return found, nil
}

func runningSwipt(ctx context.Context, name string) (*clientConnection, error) {
	wanted := labelName(name)
	stored, err := loadStoredDevices()
	if err != nil {
		return nil, err
	}
	_, err = discoverDevices(ctx, stored, func(services []publishedService) bool {
		return slices.ContainsFunc(services, func(it publishedService) bool {
			return sameName(it.name, wanted)
		})
	})
	if err != nil {
		return nil, err
	}
	known, ok := findStoredName(stored, wanted)
	if !ok {
		return nil, nil
	}
	endpoint, err := parseEndpointURL(stored[known])
	if err != nil {
		return nil, err
	}
	client := newClient(endpoint)
	infoCtx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	_, err = invokeUnary[proto.GetInfoResponse](infoCtx, client, "/swipt.SystemService/GetInfo", &emptypb.Empty{})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var rpc *rpcError
		if !errors.As(err, &rpc) {
			return nil, err
		}
		if rpc.code == codeUnauthenticated {
			fmt.Fprintln(os.Stderr, tr("error", vars{"message": rpc.message}))
		}
		return nil, nil
	}
	return client, nil
}

func tryUnlock(ctx context.Context, client *clientConnection) (string, error) {
	var scriptFailure string
	err := invokeServerStream[proto.ExecuteResponse](ctx, client, "/swipt.REPLService/Execute", &proto.ExecuteRequest{
		Code:    "await device.unlock()",
		Program: false,
	}, func(resp *proto.ExecuteResponse) error {
		if errPart, ok := resp.Part.(*proto.ExecuteResponse_Error); ok && errPart.Error != nil && scriptFailure == "" {
			scriptFailure = errPart.Error.Message
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if rpc, ok := errors.AsType[*rpcError](err); ok {
			return rpc.message, nil
		}
		return "", err
	}
	return scriptFailure, nil
}

func requiresTokenHint(found publishedService) string {
	return tr("connection.requiresTokenHint", vars{
		"device": found.name,
		"url":    withToken(found.url, "TOKEN"),
	})
}

func attachSession(ctx context.Context, given string) (*clientConnection, error) {
	stored, err := loadStoredDevices()
	if err != nil {
		return nil, err
	}
	var endpoint parsedEndpoint
	switch {
	case given != "" && strings.ContainsAny(given, ":/"):
		endpoint, err = parseEndpointURL(given)
		if err != nil {
			return nil, err
		}
	case given != "":
		name := labelName(given)
		known, exists := findStoredName(stored, name)
		if !exists {
			foundList, discErr := discoverDevices(ctx, stored, func(services []publishedService) bool {
				return slices.ContainsFunc(services, func(it publishedService) bool {
					return sameName(it.name, name)
				})
			})
			if discErr != nil {
				return nil, discErr
			}
			idx := slices.IndexFunc(foundList, func(it publishedService) bool {
				return sameName(it.name, name)
			})
			if idx < 0 {
				return nil, E.New(tr("connection.notFoundHint", vars{"device": name}))
			}
			if foundList[idx].authenticates {
				return nil, E.New(requiresTokenHint(foundList[idx]))
			}
			known = foundList[idx].name
		}
		endpoint, err = parseEndpointURL(stored[known])
		if err != nil {
			return nil, err
		}
	default:
		var found []publishedService
		if len(stored) == 0 {
			found, err = discoverDevices(ctx, stored, nil)
			if err != nil {
				return nil, err
			}
		}
		names := make([]string, 0, len(stored))
		for k := range stored {
			names = append(names, k)
		}
		slices.Sort(names)
		if len(names) == 0 {
			var locked []string
			for _, it := range found {
				if it.authenticates {
					locked = append(locked, requiresTokenHint(it))
				}
			}
			if len(locked) > 0 {
				return nil, E.New(strings.Join(locked, "\n"))
			}
			return nil, E.New(t("connection.none"))
		}
		if len(names) > 1 {
			return nil, E.New(tr("connection.ambiguous", vars{"devices": strings.Join(names, ", ")}))
		}
		endpoint, err = parseEndpointURL(stored[names[0]])
		if err != nil {
			return nil, err
		}
	}
	recordTargetURL(ctx, endpoint.url)
	return newClient(endpoint), nil
}

func connectionStateText(conn *proto.DeviceConnection) string {
	if conn == nil {
		return ""
	}
	var state string
	switch conn.State {
	case proto.DeviceConnectionState_DEVICE_CONNECTION_STATE_STOPPED:
		state = t("connection.state.stopped")
	case proto.DeviceConnectionState_DEVICE_CONNECTION_STATE_CONNECTING:
		state = t("connection.state.connecting")
	case proto.DeviceConnectionState_DEVICE_CONNECTION_STATE_PREPARING:
		state = t("connection.state.preparing")
	case proto.DeviceConnectionState_DEVICE_CONNECTION_STATE_RUNNING:
		state = t("connection.state.running")
	case proto.DeviceConnectionState_DEVICE_CONNECTION_STATE_FAILED:
		state = t("connection.state.failed")
	}
	var problem string
	switch conn.Problem {
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_UNREACHABLE:
		problem = t("connection.problem.unreachable")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_PAIRING_REJECTED:
		problem = t("connection.problem.pairingRejected")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_DEVELOPER_MODE_OFF:
		problem = t("connection.problem.developerModeOff")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_DISK_IMAGE_MISSING:
		problem = t("connection.problem.diskImageMissing")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_DISK_IMAGE_MOUNT_FAILED:
		problem = t("connection.problem.diskImageMountFailed")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_DEVICE_UNSUPPORTED:
		problem = t("connection.problem.deviceUnsupported")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_SCREEN_IN_USE:
		problem = t("connection.problem.screenInUse")
	case proto.DeviceConnectionProblem_DEVICE_CONNECTION_PROBLEM_VPN_PEER_ADDRESS_MISSING:
		problem = t("connection.problem.vpnPeerAddressMissing")
	}
	var tags []string
	if state != "" {
		tags = append(tags, state)
	}
	if problem != "" {
		tags = append(tags, problem)
	}
	var parts []string
	if len(tags) > 0 {
		parts = append(parts, strings.Join(tags, ", "))
	}
	if conn.Message != "" {
		parts = append(parts, conn.Message)
	}
	return strings.Join(parts, ": ")
}

type probeOutcome struct {
	cells     []string
	reachable bool
}

func probeDeviceEndpoint(ctx context.Context, rawURL string) probeOutcome {
	endpoint, err := parseEndpointURL(rawURL)
	if err != nil {
		return probeOutcome{cells: []string{t("connection.offline")}}
	}
	info, err := invokeUnary[proto.GetInfoResponse](ctx, newClient(endpoint), "/swipt.SystemService/GetInfo", &emptypb.Empty{})
	if err != nil {
		if isUnauthenticated(err) {
			return probeOutcome{cells: []string{t("connection.requiresToken")}, reachable: true}
		}
		rpc, answered := errors.AsType[*rpcError](err)
		switch {
		case !answered || rpc.code == codeUnavailable || ctx.Err() != nil:
			return probeOutcome{cells: []string{t("connection.offline")}}
		case rpc.code == codeFailedPrecondition:
			return probeOutcome{cells: []string{t("connection.requiresUpdate")}, reachable: true}
		default:
			return probeOutcome{cells: []string{t("connection.state.failed")}, reachable: true}
		}
	}
	version := info.AppVersion
	if info.AppBuild != "" {
		version = info.AppVersion + " (" + info.AppBuild + ")"
	}
	return probeOutcome{cells: []string{version, connectionStateText(info.DeviceConnection)}, reachable: true}
}

func addDeviceCommand(ctx context.Context, rawURL string) error {
	endpoint, err := parseEndpointURL(rawURL)
	if err != nil {
		return err
	}
	recordTargetURL(ctx, endpoint.url)
	info, err := invokeUnary[proto.GetInfoResponse](ctx, newClient(endpoint), "/swipt.SystemService/GetInfo", &emptypb.Empty{})
	if err != nil {
		return err
	}
	name := labelName(info.DeviceName)
	if name == "" {
		parsed, _ := url.Parse(endpoint.url)
		name = parsed.Hostname()
	}
	stored, err := loadStoredDevices()
	if err != nil {
		return err
	}
	if prev, exists := findStoredName(stored, name); exists {
		delete(stored, prev)
	}
	stored[name] = rawURL
	if err = saveStoredDevices(stored); err != nil {
		return err
	}
	fmt.Println(tr("connection.added", vars{"device": name}))
	return nil
}

func removeDeviceCommand(rawName string) error {
	stored, err := loadStoredDevices()
	if err != nil {
		return err
	}
	name, exists := findStoredName(stored, labelName(rawName))
	if !exists {
		return E.New(tr("connection.notFound", vars{"device": rawName}))
	}
	delete(stored, name)
	if err = saveStoredDevices(stored); err != nil {
		return err
	}
	fmt.Println(tr("connection.removed", vars{"name": name}))
	return nil
}
