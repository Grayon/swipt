package device

import (
	"context"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

func (p *Phone) SetLocation(ctx context.Context, latitude, longitude float64) error {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	p.locationAccess.Lock()
	defer p.locationAccess.Unlock()
	if err = c.backend.SetLocation(ctx, latitude, longitude); err != nil {
		p.attached(c)
		return err
	}
	p.keepLocation(latitude, longitude)
	return nil
}

func (p *Phone) RestoreLocation(latitude, longitude float64) {
	p.locationAccess.Lock()
	p.keepLocation(latitude, longitude)
	p.locationAccess.Unlock()
	if c := p.connection.currentConn(); c != nil {
		p.attached(c)
	}
}

func (p *Phone) keepLocation(latitude, longitude float64) {
	if p.location == nil {
		p.location = &simulatedLocation{release: p.connection.hold()}
	}
	p.location.latitude, p.location.longitude = latitude, longitude
}

func (p *Phone) ClearLocation(ctx context.Context) error {
	p.locationAccess.Lock()
	defer p.locationAccess.Unlock()
	if p.location != nil {
		defer p.location.release()
		p.location = nil
	}
	c := p.connection.currentConn()
	if c == nil {
		return nil
	}
	ctx, cancel := c.operation(ctx)
	defer cancel()
	return c.backend.ClearLocation(ctx)
}

func (p *Phone) attached(c *conn) {
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		defer cancel()
		p.locationAccess.Lock()
		defer p.locationAccess.Unlock()
		if p.location == nil {
			return
		}
		if err := c.backend.SetLocation(ctx, p.location.latitude, p.location.longitude); err != nil && c.ctx.Err() == nil {
			p.logger.Warn(E.Cause(err, "simulate the location again"))
		}
	}()
}
