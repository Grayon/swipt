package libSwipt

import "github.com/swipt-automation/swipt/internal/tailscale"

const (
	TailscaleStateStarting         = int32(tailscale.StateStarting)
	TailscaleStateStopped          = int32(tailscale.StateStopped)
	TailscaleStateNeedsLogin       = int32(tailscale.StateNeedsLogin)
	TailscaleStateNeedsMachineAuth = int32(tailscale.StateNeedsMachineAuth)
	TailscaleStateRunning          = int32(tailscale.StateRunning)
)

type TailscaleStatus struct {
	State     int32
	LoginName string
	Tailnet   string
	DNSName   string
	Addresses StringIterator
}
