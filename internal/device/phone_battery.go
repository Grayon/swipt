package device

import (
	"context"

	"github.com/swipt-automation/swipt/internal/coredevice/diagnostics"
)

func (p *Phone) Battery(ctx context.Context) (diagnostics.BatteryInfo, error) {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return diagnostics.BatteryInfo{}, err
	}
	defer done()
	return c.backend.Battery(ctx)
}
