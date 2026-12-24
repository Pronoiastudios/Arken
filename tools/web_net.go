package tools

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"syscall"
	"time"
)

var errPrivateAddress = errors.New("refusing to fetch a private or loopback address")

// resolveCache memoizes DNS answers for one fetch: the initial host plus
// any redirect hops, which inherit the request context. One lookup per host
// feeds the pre-flight policy check, the redirect guard, and the dial pin,
// so a later resolution can neither disagree with the verdict nor add
// latency. Policy is unified everywhere: a name is refused only when none
// of its answers is public (IP literals are judged directly).
type resolveCache struct {
	mu    sync.Mutex
	addrs map[string][]net.IPAddr
}

type resolveCacheKey struct{}

func withResolveCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, resolveCacheKey{}, &resolveCache{addrs: map[string][]net.IPAddr{}})
}

func lookupAddrs(ctx context.Context, host string) ([]net.IPAddr, error) {
	if c, ok := ctx.Value(resolveCacheKey{}).(*resolveCache); ok && c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if a, hit := c.addrs[host]; hit {
			return a, nil
		}
		a, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		c.addrs[host] = a
		return a, nil
	}
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// publicAddr returns the first public address for host, or nil when every
// answer is private. IP literals never touch DNS.
func publicAddr(host string, addrs []net.IPAddr) net.IP {
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateIP(ip) {
			return nil
		}
		return ip
	}
	for _, ia := range addrs {
		if !isPrivateIP(ia.IP) {
			return ia.IP
		}
	}
	return nil
}

// dialContext pins the connection to the exact IP the policy check vetted
// (resolved once per host via the request cache). Without the pin, DNS is
// resolved again inside the transport moments later, so a domain that
// alternates between a public and a private answer could pass the guard
// and land on the loopback/LAN anyway.
func (w *WebsearchTool) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil {
		if !w.allowPrivate && isPrivateIP(ip) {
			return nil, errPrivateAddress
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	ips, err := lookupAddrs(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("could not resolve %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("could not resolve %s: no addresses found", host)
	}
	var lastErr error
	for _, ia := range ips {
		if !w.allowPrivate && isPrivateIP(ia.IP) {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Reserve time for other answers when one address is unreachable.
		d := net.Dialer{Timeout: 30 * time.Second}
		hostIP := ia.IP.String()
		if ia.Zone != "" {
			hostIP += "%" + ia.Zone
		}
		conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(hostIP, port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		return nil, errPrivateAddress
	}
	return nil, lastErr
}

func isPrivateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func isConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
