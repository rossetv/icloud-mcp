package apple

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

var errDial = errors.New("not one of Apple's addresses, not dialled")

// Shared address space, which netip does not count as private.
var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// Transport dials the listed hosts at port 443 and nothing else. It is this
// program's own check: macOS cannot hold a program to a host.
func Transport() http.RoundTripper {
	d := &net.Dialer{Timeout: 15 * time.Second, Control: publicOnly}
	return &http.Transport{
		Proxy: nil, // straight to Apple, whatever the environment says
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil || port != "443" || !login.AllowedHost(host) {
				return nil, errDial
			}
			return d.DialContext(ctx, network, addr)
		},
		DisableKeepAlives:      true, // a fresh connection each time, so Go never repeats a request
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    15 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// publicOnly sees the address a name resolved to, before it is connected to.
func publicOnly(_, address string, _ syscall.RawConn) error {
	a, err := netip.ParseAddrPort(address)
	if err != nil {
		return errDial
	}
	ip := a.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNAT.Contains(ip) {
		return errDial
	}
	return nil
}
