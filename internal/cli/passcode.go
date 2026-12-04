package cli

import (
	"context"
	"slices"
)

var (
	iosPasscodeTypes     = []string{"pin", "numeric", "alphanumeric"}
	androidPasscodeTypes = []string{"pin", "pattern", "password", "none"}
	allPasscodeTypes     = []string{"pin", "numeric", "alphanumeric", "pattern", "password", "none"}
)

type passcodeConfig struct {
	Passcode string `json:"passcode"`
	Type     string `json:"type"`
}

func validatePasscodeType(p passcodeFlags) error {
	if !p.hasType() {
		return nil
	}
	if !slices.Contains(allPasscodeTypes, p.passcodeType) {
		return usageError(tr("passcode.invalidType", vars{
			"value": quoteJSON(p.passcodeType),
			"types": "pin, numeric, alphanumeric, pattern, password, none",
		}))
	}
	return nil
}

func isAllDigits(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

func isPrintableASCII(text string, minLen int, maxLen int) bool {
	if len(text) < minLen || len(text) > maxLen {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < 0x20 || text[i] > 0x7e {
			return false
		}
	}
	return true
}

func passcodeOfValues(code string, kind string, hasKind bool, platform string) (*passcodeConfig, error) {
	allowed := iosPasscodeTypes
	allowedList := "pin, numeric, alphanumeric"
	if platform == "android" {
		allowed = androidPasscodeTypes
		allowedList = "pin, pattern, password, none"
	}
	if !hasKind {
		kind = "pin"
	}
	if !slices.Contains(allowed, kind) {
		return nil, usageError(tr("passcode.invalidType", vars{
			"value": quoteJSON(kind),
			"types": allowedList,
		}))
	}
	if platform == "android" {
		if kind == "none" {
			if code != "" {
				return nil, usageError(t("passcode.invalidNone"))
			}
			if hasKind {
				return &passcodeConfig{Passcode: "", Type: "none"}, nil
			}
			return nil, nil
		}
		if code == "" {
			return nil, nil
		}
		switch kind {
		case "pin":
			if !isAllDigits(code) || len(code) < 4 || len(code) > 16 {
				return nil, usageError(t("passcode.invalidAndroidPin"))
			}
			return &passcodeConfig{Passcode: code, Type: kind}, nil
		case "pattern":
			if len(code) < 4 || len(code) > 9 {
				return nil, usageError(t("passcode.invalidPattern"))
			}
			var seen [10]bool
			for i := 0; i < len(code); i++ {
				ch := code[i]
				if ch < '1' || ch > '9' || seen[ch-'0'] {
					return nil, usageError(t("passcode.invalidPattern"))
				}
				seen[ch-'0'] = true
			}
			return &passcodeConfig{Passcode: code, Type: kind}, nil
		default:
			if !isPrintableASCII(code, 4, 16) {
				return nil, usageError(t("passcode.invalidPassword"))
			}
			return &passcodeConfig{Passcode: code, Type: kind}, nil
		}
	}
	if code == "" {
		return nil, nil
	}
	digits := isAllDigits(code)
	if kind == "pin" && (!digits || len(code) != 4 && len(code) != 6) {
		return nil, usageError(t("passcode.invalidPin"))
	}
	if kind == "numeric" && !digits {
		return nil, usageError(t("passcode.invalidNumeric"))
	}
	if !isPrintableASCII(code, 1, 64) {
		return nil, usageError(t("passcode.invalidAlphanumeric"))
	}
	return &passcodeConfig{Passcode: code, Type: kind}, nil
}

func passcodeOf(p passcodeFlags, platform string) (*passcodeConfig, error) {
	return passcodeOfValues(p.passcode, p.passcodeType, p.hasType(), platform)
}

func askPasscode(ctx context.Context, platform string) (*passcodeConfig, error) {
	var choices []choice[string]
	if platform == "android" {
		choices = []choice[string]{
			{name: t("passcode.androidPin"), short: t("passcode.androidPinDetail"), value: "pin"},
			{name: t("passcode.pattern"), short: t("passcode.patternDetail"), value: "pattern"},
			{name: t("passcode.password"), short: t("passcode.passwordDetail"), value: "password"},
			{name: t("passcode.none"), short: t("passcode.noneDetail"), value: "none"},
			{name: t("noThanks"), value: ""},
		}
	} else {
		choices = []choice[string]{
			{name: t("passcode.pin"), short: t("passcode.pinDetail"), value: "pin"},
			{name: t("passcode.numeric"), short: t("passcode.numericDetail"), value: "numeric"},
			{name: t("passcode.alphanumeric"), short: t("passcode.alphanumericDetail"), value: "alphanumeric"},
			{name: t("noThanks"), value: ""},
		}
	}
	selectedType, err := selectStream(ctx, t("passcode.setUp"), choiceStream[string]{
		current: func() choiceSnapshot[string] {
			return choiceSnapshot[string]{choices: choices}
		},
		subscribe: func(func()) func() {
			return func() {}
		},
	})
	if err != nil || selectedType == "" {
		return nil, err
	}
	if platform == "android" && selectedType == "none" {
		return &passcodeConfig{Passcode: "", Type: "none"}, nil
	}
	promptMsg := t("passcode.prompt")
	if platform == "android" && selectedType == "pattern" {
		promptMsg = t("passcode.patternPrompt")
	}
	entered, err := askPassword(ctx, promptMsg, func(text string) string {
		if text == "" {
			return t("passcode.empty")
		}
		if _, valErr := passcodeOfValues(text, selectedType, true, platform); valErr != nil {
			return valErr.Error()
		}
		return ""
	})
	if err != nil {
		return nil, err
	}
	return passcodeOfValues(entered, selectedType, true, platform)
}
