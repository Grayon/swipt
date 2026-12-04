package libSwipt

import (
	"context"
	"encoding/json"
	"time"

	"github.com/swipt-automation/swipt/internal/cloudflare"
)

const (
	CloudflareModeQuickTunnel = int32(cloudflare.ModeQuickTunnel)
	CloudflareModeTunnel      = int32(cloudflare.ModeTunnel)
)

const zoneLookupTimeout = 30 * time.Second

type CloudflareAccount struct {
	Credential  string
	ZoneName    string
	AccountName string
}

type CloudflareLogin struct {
	login *cloudflare.Login
}

func NewCloudflareLogin() *CloudflareLogin {
	return &CloudflareLogin{login: cloudflare.NewLogin()}
}

func (l *CloudflareLogin) LoginURL() string {
	return l.login.URL()
}

func (l *CloudflareLogin) Complete() (*CloudflareAccount, error) {
	account, err := l.login.Wait()
	if err != nil {
		return nil, err
	}
	credential, err := json.Marshal(account)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), zoneLookupTimeout)
	defer cancel()
	zone, err := account.Zone(ctx)
	if err != nil {
		return nil, err
	}
	return &CloudflareAccount{Credential: string(credential), ZoneName: zone.Name, AccountName: zone.Account.Name}, nil
}

func (l *CloudflareLogin) Cancel() {
	l.login.Cancel()
}
