//go:build !android

package libSwipt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/automation"
)

type SwipletInfo struct {
	ID            string
	Directory     string
	Manifest      *SwipletManifest
	NeedsUpdate   bool
	InterfaceFile string
}

type SwipletInfoIterator interface {
	Len() int32
	HasNext() bool
	Next() *SwipletInfo
}

var _ SwipletInfoIterator = (*iterator[*SwipletInfo])(nil)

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
