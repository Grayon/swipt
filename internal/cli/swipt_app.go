package cli

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

const (
	swiptBundleID        = "io.nekohasekai.swipt"
	swiptBundleTeam      = "P8XK3KHB48"
	publishLocalArgument = "--publish-local-network"
	setupLaunchArgument  = "--setup"

	appDatabasePath = "Library/Application Support/Swipt.sqlite"
	appPairingPath  = "Library/Application Support/PairingRecord.plist"
)

var (
	teamIDPattern     = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	sideloadedPattern = regexp.MustCompile(`^io\.nekohasekai\.swipt(?:\.([A-Z0-9]{10}))?$`)

	initialAppSchema = []string{
		`CREATE TABLE grdb_migrations (identifier TEXT NOT NULL PRIMARY KEY)`,
		`CREATE TABLE "preferences" ("name" TEXT PRIMARY KEY NOT NULL, "data" BLOB NOT NULL)`,
		`CREATE TABLE "swiplets" ("id" TEXT PRIMARY KEY NOT NULL, "position" INTEGER NOT NULL, "etag" TEXT NOT NULL)`,
		`CREATE TABLE "repositories" ("url" TEXT PRIMARY KEY NOT NULL, "position" INTEGER NOT NULL, "name" TEXT NOT NULL, "localizedNames" TEXT, "iconColor" TEXT, "iconSymbol" TEXT, "image" BLOB, "etag" TEXT NOT NULL)`,
		`CREATE TABLE "repositorySwiplets" ("repository" TEXT NOT NULL REFERENCES "repositories"("url") ON DELETE CASCADE, "position" INTEGER NOT NULL, "id" TEXT NOT NULL, "name" TEXT NOT NULL, "localizedNames" TEXT NOT NULL, "description" TEXT NOT NULL, "version" TEXT NOT NULL, "versionCode" INTEGER NOT NULL, "iconColor" TEXT, "iconSymbol" TEXT, "url" TEXT NOT NULL, "sha256" TEXT NOT NULL, PRIMARY KEY ("repository", "id"))`,
		`INSERT INTO grdb_migrations VALUES ('0.1.0')`,
	}
)

type swiptInstalledApp struct {
	iosApplication
	team string
}

func listSwiptApps(ctx context.Context, dev iosDevice) ([]swiptInstalledApp, error) {
	all, err := iosApps(ctx, dev)
	if err != nil {
		return nil, err
	}
	var found []swiptInstalledApp
	for _, app := range all {
		match := sideloadedPattern.FindStringSubmatch(app.BundleIdentifier)
		if match == nil {
			continue
		}
		team := match[1]
		if team == "" {
			team = swiptBundleTeam
		}
		found = append(found, swiptInstalledApp{iosApplication: app, team: team})
	}
	return found, nil
}

func saveAppPreferences(ctx context.Context, dev iosDevice, id string, prefs map[string]any) error {
	exists, err := iosContainerHasFile(ctx, dev, id, appDatabasePath)
	if err != nil {
		return err
	}
	if exists {
		if err = iosTerminateApp(ctx, dev, id); err != nil {
			return err
		}
	}
	sqlQuote := func(text string) string {
		return "'" + strings.ReplaceAll(text, "'", "''") + "'"
	}
	var statements []string
	if !exists {
		statements = append(statements, initialAppSchema...)
	}
	keys := make([]string, 0, len(prefs))
	for k := range prefs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, name := range keys {
		encoded, encErr := json.Marshal(prefs[name])
		if encErr != nil {
			return encErr
		}
		statements = append(statements, "INSERT OR REPLACE INTO preferences VALUES ("+sqlQuote(name)+", CAST("+sqlQuote(string(encoded))+" AS BLOB))")
	}
	var script strings.Builder
	for _, stmt := range statements {
		script.WriteString(stmt)
		script.WriteString(";\n")
	}
	_, err = iosContainerSQL(ctx, dev, id, appDatabasePath, script.String(), false)
	return err
}

func setUpAutoUnlock(ctx context.Context, dev iosDevice, id string, passcode passcodeConfig) error {
	typeIdx := max(slices.Index(iosPasscodeTypes, passcode.Type), 0)
	return saveAppPreferences(ctx, dev, id, map[string]any{
		"autoUnlocks":            true,
		"autoUnlockPasscodeType": typeIdx,
		"autoUnlockPasscode":     passcode.Passcode,
		"autoUnlockSetUp":        true,
	})
}

func savedAppPasscode(ctx context.Context, dev iosDevice, id string) (*passcodeConfig, error) {
	rows, err := iosContainerSQL(ctx, dev, id, appDatabasePath, "SELECT name, CAST(data AS TEXT) AS value FROM preferences WHERE name LIKE 'autoUnlock%'", true)
	if err != nil {
		return nil, err
	}
	var autoUnlocks bool
	var passcode string
	var typeIndex int
	for _, row := range rows {
		name, okName := row["name"].(string)
		rawVal, okVal := row["value"].(string)
		if !okName || !okVal {
			continue
		}
		switch name {
		case "autoUnlocks":
			_ = json.Unmarshal([]byte(rawVal), &autoUnlocks)
		case "autoUnlockPasscode":
			_ = json.Unmarshal([]byte(rawVal), &passcode)
		case "autoUnlockPasscodeType":
			_ = json.Unmarshal([]byte(rawVal), &typeIndex)
		}
	}
	if !autoUnlocks || passcode == "" {
		return nil, nil
	}
	kind := iosPasscodeTypes[0]
	if typeIndex >= 0 && typeIndex < len(iosPasscodeTypes) {
		kind = iosPasscodeTypes[typeIndex]
	}
	return &passcodeConfig{Passcode: passcode, Type: kind}, nil
}

func hasAppPairing(ctx context.Context, dev iosDevice, id string) (bool, error) {
	return iosContainerHasFile(ctx, dev, id, appPairingPath)
}

func saveAppPairing(ctx context.Context, dev iosDevice, id string) error {
	return iosPairApp(ctx, dev, id, appPairingPath)
}
