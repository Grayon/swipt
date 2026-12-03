//go:build cgo

package automation

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strconv"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/version"
)

type ActionInfo struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Expose      []Caller        `json:"expose,omitempty"`
	Stream      bool            `json:"stream,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	Output      json.RawMessage `json:"output,omitempty"`
}

type Manifest struct {
	ID              string
	Name            string
	LocalizedNames  map[string]string
	Description     string
	Version         string
	VersionCode     int64
	Icon            Icon
	MinimumAPILevel int64
	Service         bool
	Actions         []ActionInfo
	Platforms       map[OS]Platform
}

type Platform struct {
	Conditions []Condition
	Sources    string
}

type Condition struct {
	MinimumVersion string `json:"minimumVersion,omitempty"`
	BelowVersion   string `json:"belowVersion,omitempty"`
	Jailbroken     bool   `json:"jailbroken,omitempty"`
	MinimumSDK     int64  `json:"minimumSDK,omitempty"`
	BelowSDK       int64  `json:"belowSDK,omitempty"`
}

const platformsAPILevel = 4

func (m Manifest) Symbol(target OS) string {
	return cmp.Or(m.Icon.Symbol(target), defaultSymbols[target])
}

type manifestFields struct {
	ID                string                 `json:"id"`
	Name              string                 `json:"name"`
	LocalizedNames    map[string]string      `json:"localizedNames"`
	Description       string                 `json:"description"`
	Version           string                 `json:"version"`
	VersionCode       int64                  `json:"versionCode"`
	Icon              Icon                   `json:"icon"`
	MinimumAPILevel   int64                  `json:"minimumAPILevel"`
	MinimumIOSVersion json.Number            `json:"minimumIOSVersion"`
	Service           bool                   `json:"service"`
	Actions           []ActionInfo           `json:"actions"`
	Platforms         map[OS]json.RawMessage `json:"platforms"`
}

func ParseManifest(data []byte) (Manifest, error) {
	known := manifestFields{Icon: defaultIcon, MinimumAPILevel: 1}
	if err := json.Unmarshal(data, &known); err != nil {
		return Manifest{}, E.Cause(err, "read ", ManifestFile)
	}
	var platforms map[OS]Platform
	var err error
	switch {
	case len(known.Platforms) > 0:
		platforms, err = parsePlatforms(known.Platforms)
	case known.MinimumAPILevel < platformsAPILevel:
		platforms, err = parseLegacyIOS(known.MinimumIOSVersion)
	default:
		err = E.New("it declares no platforms")
	}
	if err != nil {
		return Manifest{}, E.Cause(err, "read ", ManifestFile)
	}
	return Manifest{
		ID: known.ID, Name: known.Name, LocalizedNames: known.LocalizedNames, Description: known.Description, Version: known.Version,
		VersionCode: known.VersionCode, Icon: known.Icon, MinimumAPILevel: known.MinimumAPILevel,
		Service: known.Service, Actions: known.Actions, Platforms: platforms,
	}, nil
}

func parsePlatforms(declared map[OS]json.RawMessage) (map[OS]Platform, error) {
	platforms := make(map[OS]Platform)
	for target, raw := range declared {
		switch target {
		case IOS, Android:
		default:
			continue
		}
		platform, err := ParsePlatform(target, raw)
		if err != nil {
			return nil, err
		}
		platform.Sources = path.Join(SourceFolder, string(target))
		platforms[target] = platform
	}
	return platforms, nil
}

func ParsePlatform(target OS, raw []byte) (Platform, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return Platform{}, nil
	}
	var conditions []Condition
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &conditions); err != nil {
			return Platform{}, err
		}
		if len(conditions) == 0 {
			return Platform{}, E.New("the ", target, " platform has no conditions")
		}
	} else {
		var single Condition
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return Platform{}, err
		}
		conditions = []Condition{single}
	}
	for _, condition := range conditions {
		if err := validateCondition(target, condition); err != nil {
			return Platform{}, err
		}
	}
	return Platform{Conditions: conditions}, nil
}

func FormatPlatform(platform Platform) string {
	if len(platform.Conditions) == 0 {
		return ""
	}
	var value any = platform.Conditions
	if len(platform.Conditions) == 1 {
		value = platform.Conditions[0]
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func validateCondition(target OS, condition Condition) error {
	switch target {
	case IOS:
		if condition.MinimumSDK != 0 || condition.BelowSDK != 0 {
			return E.New("the iOS condition specifies an Android SDK")
		}
		if condition.MinimumVersion == "" && condition.BelowVersion == "" && !condition.Jailbroken {
			return E.New("the iOS condition is empty")
		}
		var minimum version.Version
		if condition.MinimumVersion != "" {
			var ok bool
			minimum, ok = version.Parse(condition.MinimumVersion)
			if !ok {
				return E.New("the minimum iOS version ", strconv.Quote(condition.MinimumVersion), " is not a version")
			}
		}
		if condition.BelowVersion != "" {
			below, ok := version.Parse(condition.BelowVersion)
			if !ok || (version.Version{}).AtLeast(below) {
				return E.New("the upper iOS version ", strconv.Quote(condition.BelowVersion), " is not a positive version")
			}
			if condition.MinimumVersion != "" && minimum.AtLeast(below) {
				return E.New("the iOS version range ", condition.MinimumVersion, "..<", condition.BelowVersion, " is empty")
			}
		}
	case Android:
		if condition.MinimumVersion != "" || condition.BelowVersion != "" || condition.Jailbroken {
			return E.New("the Android condition specifies an iOS requirement")
		}
		if condition.MinimumSDK < 0 || condition.BelowSDK < 0 || (condition.MinimumSDK == 0 && condition.BelowSDK == 0) {
			return E.New("the Android SDK condition is invalid")
		}
		effectiveMin := max(condition.MinimumSDK, 1)
		if condition.BelowSDK != 0 && condition.BelowSDK <= effectiveMin {
			return E.New("the Android SDK range ", effectiveMin, "..<", condition.BelowSDK, " is empty")
		}
	}
	return nil
}

func parseLegacyIOS(minimumIOSVersion json.Number) (map[OS]Platform, error) {
	var conditions []Condition
	if minimumIOSVersion != "" {
		number, err := minimumIOSVersion.Float64()
		minimum := strconv.FormatFloat(number, 'f', -1, 64)
		if parsed, isVersion := version.Parse(minimum); err != nil || !isVersion || len(parsed) > 2 {
			return nil, E.New("the minimum iOS version ", minimumIOSVersion.String(), " is not a version")
		}
		conditions = []Condition{{MinimumVersion: minimum}}
	}
	return map[OS]Platform{IOS: {Conditions: conditions, Sources: SourceFolder}}, nil
}

func LoadManifest(directory string) (Manifest, error) {
	data, err := os.ReadFile(filepath.Join(directory, ManifestFile))
	if err != nil {
		return Manifest{}, err
	}
	return ParseManifest(data)
}
