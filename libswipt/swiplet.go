//go:build !android

package libSwipt

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	Name    string
	Title   string
	Summary string
	Stream  bool
	expose  []automation.Caller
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
			return &SwipletAction{Name: action.Name, Title: action.Title, Summary: action.Description, Stream: action.Stream, expose: action.Expose}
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

type SwipletInfo struct {
	ID            string
	Directory     string
	Manifest      *SwipletManifest
	NeedsUpdate   bool
	InterfaceFile string
}

func (p *Platform) Swiplets() (SwipletInfoIterator, error) {
	swiplets, err := p.host.Swiplets()
	if err != nil {
		return nil, err
	}
	return newIterator(common.Map(swiplets, func(swiplet automation.Swiplet) *SwipletInfo {
		info := &SwipletInfo{ID: swiplet.ID, Directory: swiplet.Directory, Manifest: newSwipletManifest(swiplet.Manifest)}
		switch err := p.host.Compatible(swiplet.Manifest); {
		case err == nil:
			info.InterfaceFile = filepath.Join(swiplet.Directory, swiplet.Platform.Sources, automation.InterfaceFile)
		case errors.Is(err, automation.ErrSwipletOutdated):
			info.NeedsUpdate = true
		}
		return info
	})), nil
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

func (p *Platform) InstallSwiplet(file string) *SwipletInstall {
	id, err := p.installSwiplet(file)
	return newSwipletInstall(id, err)
}

func (p *Platform) SwipletCompatible(minimumAPILevel int64, platform string) bool {
	parsed, err := automation.ParsePlatform(deviceOS, []byte(platform))
	if err != nil {
		return false
	}
	return p.host.Compatible(automation.Manifest{
		MinimumAPILevel: minimumAPILevel, Platforms: map[automation.OS]automation.Platform{deviceOS: parsed},
	}) == nil
}

func newSwipletInstall(id string, err error) *SwipletInstall {
	var incompatible *automation.PlatformIncompatibleError
	switch {
	case err == nil:
		return &SwipletInstall{ID: id}
	case errors.Is(err, automation.ErrOutdated):
		return &SwipletInstall{ErrorCode: SwipletErrorOutdated, ErrorMessage: err.Error()}
	case errors.Is(err, automation.ErrSwipletOutdated):
		return &SwipletInstall{ErrorCode: SwipletErrorSwipletOutdated, ErrorMessage: err.Error()}
	case errors.As(err, &incompatible):
		return &SwipletInstall{
			ErrorCode:            SwipletErrorOSOutdated,
			ErrorMessage:         err.Error(),
			MinimumOSVersion:     incompatible.Minimum,
			BelowOSVersion:       incompatible.Below,
			JailbreakRequired:    incompatible.Jailbroken,
			JailbreakAlternative: incompatible.Either,
		}
	case errors.As(err, new(*automation.UnsupportedOSError)):
		return &SwipletInstall{ErrorCode: SwipletErrorUnsupportedOS, ErrorMessage: err.Error()}
	default:
		return &SwipletInstall{ErrorCode: SwipletErrorFailed, ErrorMessage: err.Error()}
	}
}

func (p *Platform) installSwiplet(file string) (string, error) {
	archive, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer archive.Close()
	info, err := archive.Stat()
	if err != nil {
		return "", err
	}
	swiplet, err := p.host.Install(archive, info.Size())
	return swiplet.ID, err
}

func (p *Platform) RemoveSwiplet(swiplet string) error {
	return p.host.Remove(swiplet)
}

func (p *Platform) ClearSwipletData(swiplet string) error {
	return p.host.ClearData(swiplet)
}

func (p *Platform) ExportSwiplet(swiplet string, destination string) error {
	file, err := os.Create(destination)
	if err != nil {
		return err
	}
	return E.Errors(p.host.Export(swiplet, file), file.Close())
}

func (p *Platform) SwipletDatabase(client, swiplet, request string) (string, error) {
	result, err := p.host.SQLite(context.Background(), client, swiplet, []byte(request))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (p *Platform) CloseSwipletDatabases(client string) {
	p.host.CloseDatabases(client, "")
}
