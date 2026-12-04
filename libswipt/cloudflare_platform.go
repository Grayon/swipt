//go:build !android

package libSwipt

import (
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/cloudflare"
)

type CloudflareTunnelOptions struct {
	Mode     int32
	Account  string
	Hostname string
	Tunnel   string
}

type CloudflareTunnelHandler interface {
	OnState(tunnel string, hostname string)
	OnError(message string)
}

type CloudflareTunnel struct {
	tunnel *cloudflare.Tunnel
}

func (p *Platform) NewCloudflareTunnel(options *CloudflareTunnelOptions, handler CloudflareTunnelHandler) (*CloudflareTunnel, error) {
	var account cloudflare.Account
	if options.Mode == CloudflareModeTunnel {
		var err error
		account, err = cloudflare.ParseAccount(options.Account)
		if err != nil {
			return nil, err
		}
		if options.Hostname == "" {
			return nil, E.New("cloudflare: missing hostname")
		}
	}
	return &CloudflareTunnel{tunnel: cloudflare.New(cloudflare.Options{
		Mode:     cloudflare.Mode(options.Mode),
		Account:  account,
		Hostname: options.Hostname,
		State:    options.Tunnel,
		OnState:  handler.OnState,
		OnError:  func(err error) { handler.OnError(err.Error()) },
		Logger:   p.logFactory.NewLogger("cloudflare"),
	})}, nil
}

func (t *CloudflareTunnel) Close() error {
	return t.tunnel.Close()
}
