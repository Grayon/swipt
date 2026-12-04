package cli

import (
	"context"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/mdns"

	"github.com/miekg/dns"
)

const (
	hostResolvConfPath   = "/run/host/resolv.conf"
	hostDNSRetryInterval = 500 * time.Millisecond
)

type discoveredService struct {
	name      string
	host      string
	port      uint16
	txt       map[string]string
	addresses []netip.Addr
}

func hostDNSServer() (string, bool) {
	cfg, err := dns.ClientConfigFromFile(hostResolvConfPath)
	if err != nil || len(cfg.Servers) == 0 {
		return "", false
	}
	port := cfg.Port
	if port == "" {
		port = "53"
	}
	return net.JoinHostPort(cfg.Servers[0], port), true
}

func queryHostRecords(ctx context.Context, server string, fqdn string, qtype uint16) []dns.RR {
	client := &dns.Client{Timeout: hostDNSRetryInterval}
	msg := new(dns.Msg)
	msg.SetQuestion(dns.Fqdn(fqdn), qtype)
	msg.SetEdns0(4096, false)
	for {
		resp, _, err := client.ExchangeContext(ctx, msg, server)
		if err == nil && resp != nil {
			return resp.Answer
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(hostDNSRetryInterval):
		}
	}
}

func decodeTXTStrings(entries []string) map[string]string {
	txt := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, val, hasEq := strings.Cut(entry, "=")
		if hasEq && key != "" {
			txt[strings.ToLower(key)] = val
		} else if !hasEq && entry != "" {
			txt[strings.ToLower(entry)] = ""
		}
	}
	return txt
}

func browseHostDNS(ctx context.Context, serviceType string) []discoveredService {
	server, ok := hostDNSServer()
	if !ok {
		return nil
	}
	suffix := "._" + serviceType + "._tcp.local"
	var fqdns []string
	for _, rr := range queryHostRecords(ctx, server, suffix[1:], dns.TypePTR) {
		if ptr, isPTR := rr.(*dns.PTR); isPTR {
			target := strings.TrimSuffix(ptr.Ptr, ".")
			if target != "" && !slices.Contains(fqdns, target) {
				fqdns = append(fqdns, target)
			}
		}
	}
	if len(fqdns) == 0 {
		return nil
	}
	results := make([]discoveredService, len(fqdns))
	valid := make([]bool, len(fqdns))
	var wg sync.WaitGroup
	for i, fqdn := range fqdns {
		index, targetFQDN := i, fqdn
		wg.Go(func() {
			var srvs, txts []dns.RR
			var inner sync.WaitGroup
			inner.Go(func() { srvs = queryHostRecords(ctx, server, targetFQDN, dns.TypeSRV) })
			inner.Go(func() { txts = queryHostRecords(ctx, server, targetFQDN, dns.TypeTXT) })
			inner.Wait()

			var srv *dns.SRV
			for _, rr := range srvs {
				if s, isSRV := rr.(*dns.SRV); isSRV {
					srv = s
					break
				}
			}
			if srv == nil {
				return
			}
			txtMap := make(map[string]string)
			for _, rr := range txts {
				if t, isTXT := rr.(*dns.TXT); isTXT {
					maps.Copy(txtMap, decodeTXTStrings(t.Txt))
				}
			}
			instanceName := targetFQDN
			if len(targetFQDN) >= len(suffix) && strings.EqualFold(targetFQDN[len(targetFQDN)-len(suffix):], suffix) {
				instanceName = targetFQDN[:len(targetFQDN)-len(suffix)]
			}
			results[index] = discoveredService{
				name: instanceName,
				host: strings.TrimSuffix(srv.Target, "."),
				port: srv.Port,
				txt:  txtMap,
			}
			valid[index] = true
		})
	}
	wg.Wait()
	var out []discoveredService
	for i, ok := range valid {
		if ok {
			out = append(out, results[i])
		}
	}
	return out
}

func browseServices(ctx context.Context, serviceType string, onService func(discoveredService)) {
	var emitAccess sync.Mutex
	emit := func(svc discoveredService) {
		emitAccess.Lock()
		defer emitAccess.Unlock()
		onService(svc)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		browseMulticast(ctx, serviceType, emit)
	})
	wg.Go(func() {
		for _, svc := range browseHostDNS(ctx, serviceType) {
			emit(svc)
		}
	})
	wg.Wait()
}

func browseMulticast(ctx context.Context, serviceType string, onService func(discoveredService)) {
	_ = mdns.Browse(ctx, "_"+serviceType+"._tcp", func(svc mdns.Service) bool {
		lowerTXT := make(map[string]string, len(svc.Text))
		for k, v := range svc.Text {
			lowerTXT[strings.ToLower(k)] = v
		}
		onService(discoveredService{
			name:      svc.Instance,
			host:      svc.Host,
			port:      svc.Port,
			txt:       lowerTXT,
			addresses: svc.Addresses,
		})
		return ctx.Err() != nil
	})
}

func resolveHost(ctx context.Context, host string) (string, error) {
	cleanHost := strings.TrimSuffix(host, ".")
	if server, ok := hostDNSServer(); ok {
		innerCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		v4Ch := make(chan string, 1)
		v6Ch := make(chan string, 1)
		go func() {
			for _, rr := range queryHostRecords(innerCtx, server, cleanHost, dns.TypeA) {
				if a, isA := rr.(*dns.A); isA {
					if addr, ok := netip.AddrFromSlice(a.A.To4()); ok {
						v4Ch <- addr.String()
						return
					}
				}
			}
			v4Ch <- ""
		}()
		go func() {
			for _, rr := range queryHostRecords(innerCtx, server, cleanHost, dns.TypeAAAA) {
				if aaaa, isAAAA := rr.(*dns.AAAA); isAAAA {
					if addr, ok := netip.AddrFromSlice(aaaa.AAAA.To16()); ok && !addr.IsLinkLocalUnicast() {
						v6Ch <- addr.String()
						return
					}
				}
			}
			v6Ch <- ""
		}()
		if v4 := <-v4Ch; v4 != "" {
			cancel()
			return v4, nil
		}
		return <-v6Ch, nil
	}

	addrs, err := mdns.Resolve(ctx, cleanHost)
	if err != nil || len(addrs) == 0 {
		return "", err
	}
	for _, addr := range addrs {
		if addr.Is4() {
			return addr.String(), nil
		}
	}
	return addrs[0].WithZone("").String(), nil
}
