package libSwipt

import (
	"archive/zip"
	"bytes"
	"os"
	"slices"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/automation"
)

const UpdateGuide = automation.UpdateGuide

var archiveMagic = []byte("PK\x03\x04")

type SwipletIcon struct {
	Color       string
	Symbol      string
	SymbolColor string
}

func newSwipletIcon(icon automation.Icon, symbol string) *SwipletIcon {
	return &SwipletIcon{Color: icon.Color, Symbol: symbol, SymbolColor: icon.SymbolColor}
}

func LoadSwipletIcon(directory string) *SwipletIcon {
	return newSwipletIcon(automation.LoadIcon(directory, deviceOS))
}

type LocalizedName struct {
	Language string
	Name     string
}

func newLocalizedNames(names map[string]string) []*LocalizedName {
	var localized []*LocalizedName
	for language, name := range names {
		localized = append(localized, &LocalizedName{Language: language, Name: name})
	}
	return localized
}

type SwipletAction struct {
	Name        string
	Title       string
	Summary     string
	Stream      bool
	InputSchema string
	expose      []automation.Caller
}

func (a *SwipletAction) Exposed(caller string) bool {
	return slices.Contains(a.expose, automation.Caller(caller))
}

type SwipletManifest struct {
	ID             string
	Name           string
	Icon           *SwipletIcon
	Version        string
	VersionCode    int64
	Service        bool
	localizedNames []*LocalizedName
	actions        []*SwipletAction
}

func (m *SwipletManifest) LocalizedNames() LocalizedNameIterator {
	return newIterator(m.localizedNames)
}

func (m *SwipletManifest) Actions() SwipletActionIterator {
	return newIterator(m.actions)
}

func newSwipletManifest(manifest automation.Manifest) *SwipletManifest {
	return &SwipletManifest{
		ID: manifest.ID, Name: manifest.Name, Icon: newSwipletIcon(manifest.Icon, manifest.Symbol(deviceOS)), Version: manifest.Version,
		VersionCode: manifest.VersionCode, Service: manifest.Service, localizedNames: newLocalizedNames(manifest.LocalizedNames),
		actions: common.Map(manifest.Actions, func(action automation.ActionInfo) *SwipletAction {
			return &SwipletAction{
				Name: action.Name, Title: action.Title, Summary: action.Description, Stream: action.Stream,
				InputSchema: string(action.Input), expose: action.Expose,
			}
		}),
	}
}

func ReadSwipletManifest(file string) (*SwipletManifest, error) {
	archive, err := readSwipletArchive(file)
	if err != nil {
		return nil, err
	}
	return newSwipletManifest(archive.Manifest), nil
}

func readSwipletArchive(file string) (automation.Archive, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return automation.Archive{}, err
	}
	if !bytes.HasPrefix(content, archiveMagic) {
		return automation.Archive{}, E.New("the file is not a ZIP archive")
	}
	reader, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		return automation.Archive{}, E.Cause(err, "open the archive")
	}
	return automation.ReadArchive(reader)
}

type ServiceState struct {
	Enabled bool
	Status  string
	Error   string
	Since   int64
}

type SwipletInstall struct {
	ID string

	ErrorCode            int32
	ErrorMessage         string
	MinimumOSVersion     string
	BelowOSVersion       string
	JailbreakRequired    bool
	JailbreakAlternative bool
}
