package device

import (
	"context"
	"strings"

	"github.com/sagernet/sing/common"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
)

func (p *Phone) Apps(ctx context.Context) ([]apps.App, error) {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	list, err := c.backend.ListApps(ctx)
	if err != nil {
		return nil, err
	}
	common.SortBy(list, func(app apps.App) string { return strings.ToLower(app.Name) + "\x00" + app.BundleID })
	return list, nil
}

func (p *Phone) AppIcon(ctx context.Context, bundleID string) ([]byte, error) {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return c.backend.AppIcon(ctx, bundleID)
}
