package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/atomicfile"

	"github.com/spf13/cobra"
)

func passcodesStorePath() string {
	return filepath.Join(configDirectory(), "passcodes.json")
}

func loadStoredPasscodes() (map[string]*passcodeConfig, error) {
	content, err := os.ReadFile(passcodesStorePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]*passcodeConfig{}, nil
		}
		return nil, err
	}
	var stored map[string]*passcodeConfig
	if err = json.Unmarshal(content, &stored); err != nil {
		return nil, err
	}
	if stored == nil {
		stored = map[string]*passcodeConfig{}
	}
	return stored, nil
}

func saveStoredPasscode(udid string, passcode *passcodeConfig) error {
	stored, err := loadStoredPasscodes()
	if err != nil {
		return err
	}
	stored[udid] = passcode
	path := passcodesStorePath()
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(encoded, '\n'), 0o600)
}

func confirmServeAction(ctx context.Context, opts promptOptions, message string, action string, failure error) error {
	confirmed, err := choose(ctx, opts, message, []choice[bool]{
		{name: action, value: true},
		{name: t("serve.cancel"), value: false},
	}, failure)
	if err != nil {
		return err
	}
	if !confirmed {
		return falseResult{}
	}
	return nil
}

func checkRunningSwiptApps(ctx context.Context, dev iosDevice) ([]string, []string, error) {
	installed, err := listSwiptApps(ctx, dev)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, len(installed))
	for i, app := range installed {
		ids[i] = app.BundleIdentifier
	}
	runningFlags := make([]bool, len(ids))
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, bundleID string) {
			defer wg.Done()
			active, runErr := iosAppRunning(ctx, dev, bundleID)
			if runErr != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = runErr
				}
				errMu.Unlock()
				return
			}
			runningFlags[idx] = active
		}(i, id)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, nil, firstErr
	}
	var running []string
	for i, id := range ids {
		if runningFlags[i] {
			running = append(running, id)
		}
	}
	return ids, running, nil
}

func takeOverDevice(ctx context.Context, opts promptOptions, dev iosDevice) ([]string, error) {
	var ids, running []string
	var driving *publishedService
	err := stepVoid(tr("serve.checking", vars{"device": dev.Name}), true, func(func(string)) error {
		var wg sync.WaitGroup
		var errApps, errDriver error
		wg.Add(2)
		go func() {
			defer wg.Done()
			ids, running, errApps = checkRunningSwiptApps(ctx, dev)
		}()
		go func() {
			defer wg.Done()
			driving, errDriver = findDriver(ctx, dev.UDID)
		}()
		wg.Wait()
		return E.Errors(errApps, errDriver)
	})
	if err != nil {
		return nil, err
	}
	if driving != nil {
		parsedURL, _ := url.Parse(driving.url)
		computer := driving.url
		if parsedURL != nil && parsedURL.Hostname() != "" {
			computer = parsedURL.Hostname()
		}
		params := vars{"device": dev.Name, "computer": computer}
		servesErr := E.New(tr("serve.served", params))
		if driving.authenticates {
			return nil, servesErr
		}
		if err = confirmServeAction(ctx, opts, tr("serve.servedPrompt", params), tr("serve.stopDriver", params), servesErr); err != nil {
			return nil, err
		}
		if err = stepVoid(tr("serve.stoppingDriver", params), false, func(func(string)) error {
			return stopDriver(ctx, driving.url)
		}); err != nil {
			return nil, err
		}
	}
	if len(running) > 0 {
		params := vars{"device": dev.Name}
		if err = confirmServeAction(ctx, opts, tr("serve.swiptRunningPrompt", params), t("serve.quitSwipt"), E.New(tr("serve.swiptRunning", params))); err != nil {
			return nil, err
		}
		if err = stepVoid(tr("serve.quittingSwipt", params), false, func(func(string)) error {
			var wg sync.WaitGroup
			errs := make([]error, len(running))
			for i, id := range running {
				wg.Add(1)
				go func(idx int, bundleID string) {
					defer wg.Done()
					errs[idx] = iosTerminateApp(ctx, dev, bundleID)
				}(i, id)
			}
			wg.Wait()
			return E.Errors(errs...)
		}); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func resolveUnlockPasscode(ctx context.Context, pFlags passcodeFlags, promptOpts promptOptions, dev iosDevice, ids []string) (*passcodeConfig, error) {
	if pFlags.hasPasscode() {
		pc, err := passcodeOf(pFlags, "ios")
		if err != nil {
			return nil, err
		}
		if err = saveStoredPasscode(dev.UDID, pc); err != nil {
			return nil, err
		}
		return pc, nil
	}
	stored, err := loadStoredPasscodes()
	if err != nil {
		return nil, err
	}
	if existing, found := stored[dev.UDID]; found {
		return existing, nil
	}
	pc, err := step(tr("sideload.checking", vars{"device": dev.Name}), true, func(func(string)) (*passcodeConfig, error) {
		for _, id := range ids {
			found, readErr := savedAppPasscode(ctx, dev, id)
			if readErr == nil && found != nil {
				return found, nil
			}
		}
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	if pc == nil {
		if !interactive(promptOpts) {
			_ = saveStoredPasscode(dev.UDID, nil)
			return nil, nil
		}
		pc, err = askPasscode(ctx, "ios")
		if err != nil {
			return nil, err
		}
	}
	if err = saveStoredPasscode(dev.UDID, pc); err != nil {
		return nil, err
	}
	return pc, nil
}

func resolveDriverToken(token string, hasToken bool, useRandom bool) (string, error) {
	if useRandom {
		if hasToken {
			return "", usageError(t("serve.conflictingTokens"))
		}
		return randomToken(), nil
	}
	if hasToken {
		if token == "" {
			return "", usageError(t("serve.invalidToken"))
		}
		for i := 0; i < len(token); i++ {
			if token[i] < 0x21 || token[i] > 0x7e {
				return "", usageError(t("serve.invalidToken"))
			}
		}
	}
	return token, nil
}

func driverCommand() *cobra.Command {
	var (
		device    string
		pFlags    passcodeFlags
		tokenFlag string
		useRandom bool
	)
	cmd := &cobra.Command{
		Use:   "driver",
		Short: t("commands.driver.description"),
		Long:  t("commands.driver.details"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			if pFlags.hasType() {
				if _, err := passcodeOf(pFlags, "ios"); err != nil {
					return err
				}
			}
			token, err := resolveDriverToken(tokenFlag, c.Flags().Changed("token"), useRandom)
			if err != nil {
				return err
			}
			promptOpts := promptOptions{device: device}
			dev, err := trustedIOSDevice(c.Context(), promptOpts, false, false)
			if err != nil {
				return err
			}
			ids, err := takeOverDevice(c.Context(), promptOpts, dev)
			if err != nil {
				return err
			}
			passcode, err := resolveUnlockPasscode(c.Context(), pFlags, promptOpts, dev, ids)
			if err != nil {
				return err
			}
			driven, err := serveDriverProcess(c.Context(), dev.UDID, passcode, token, true)
			if err != nil {
				return err
			}
			ready, err := step(tr("serve.starting", vars{"device": dev.Name}), true, func(func(string)) (driverServingInfo, error) {
				return driven.waitServing(c.Context(), token)
			})
			if err != nil {
				return err
			}
			urlPairs := [][2]string{
				{"CLI", ready.API},
				{"MCP", ready.MCP},
				{t("serve.localNetwork"), ready.Network},
			}
			var rows [][]string
			for _, pair := range urlPairs {
				if pair[1] == "" {
					continue
				}
				u := pair[1]
				if token != "" {
					u = withToken(u, token)
				}
				rows = append(rows, []string{pair[0], u})
			}
			fmt.Printf("%s\n%s\n", ready.Device, columns(rows))
			if passcode == nil {
				fmt.Fprintln(os.Stderr, tr("serve.noPasscode", vars{"device": ready.Device, "udid": dev.UDID}))
			} else {
				fmt.Fprintln(os.Stderr, t("serve.stopHint"))
			}
			_, _ = io.Copy(os.Stderr, driven.proc.stderr)
			if err = <-driven.proc.exited; err != nil {
				return err
			}
			return c.Context().Err()
		},
	}
	stringFlag(cmd.Flags(), &device, "device", "d", "NAME|UDID", t("flags.device"))
	pFlags.bind(cmd.Flags(), t("commands.driver.passcode"), t("flags.passcodeType"))
	stringFlag(cmd.Flags(), &tokenFlag, "token", "", "TOKEN", t("commands.driver.token"))
	cmd.Flags().BoolVar(&useRandom, "random-token", false, t("commands.driver.randomToken"))
	return cmd
}
