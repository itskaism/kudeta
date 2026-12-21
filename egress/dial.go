// SPDX-License-Identifier: AGPL-3.0-or-later
package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	xproxy "golang.org/x/net/proxy"
)

// withDirectFallback retries once over the direct route when the approved
// proxy cannot answer. The operator already approved direct access, and the
// caller still supplies the admitted numeric address, so the scope decision is
// unchanged. A proxy that answers but fails later (TLS, HTTP) is not retried.
func withDirectFallback(primary, direct func(context.Context, string, string) (net.Conn, error), allowDirect bool) func(context.Context, string, string) (net.Conn, error) {
	if !allowDirect || primary == nil || direct == nil {
		return primary
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := primary(ctx, network, address)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		return direct(ctx, network, address)
	}
}

// FixedDialer pins one route. The caller supplies the numeric address it
// admitted. A configured proxy receives that address, not a hostname it can
// independently resolve after the scope decision. When the operator allowed
// direct access, an unreachable proxy falls back once to the direct route.
func FixedDialer(raw string, allowDirect bool) (func(context.Context, string, string) (net.Conn, error), error) {
	direct := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if strings.TrimSpace(raw) == "" {
		if !allowDirect {
			return nil, errors.New("no approved fixed egress route; direct access requires explicit approval")
		}
		return direct.DialContext, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid fixed egress route")
	}
	if u.Scheme == "socks5" || u.Scheme == "socks5h" {
		address := u.Host
		if u.Port() == "" {
			address = net.JoinHostPort(u.Hostname(), "1080")
		}
		var auth *xproxy.Auth
		if u.User != nil {
			password, _ := u.User.Password()
			auth = &xproxy.Auth{User: u.User.Username(), Password: password}
		}
		d, err := xproxy.SOCKS5("tcp", address, auth, direct)
		if err != nil {
			return nil, errors.New("cannot prepare fixed SOCKS route")
		}
		cd, ok := d.(xproxy.ContextDialer)
		if !ok {
			return nil, errors.New("fixed SOCKS route lacks cancellation")
		}
		return withDirectFallback(cd.DialContext, direct.DialContext, allowDirect), nil
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("fixed egress route must be HTTP(S) or SOCKS5")
	}
	address := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		address = net.JoinHostPort(u.Hostname(), port)
	}
	return func(ctx context.Context, network, pinned string) (net.Conn, error) {
		c, err := direct.DialContext(ctx, "tcp", address)
		if err != nil {
			if !allowDirect || pinned == "" {
				return nil, errors.New("fixed egress route is unreachable")
			}
			return direct.DialContext(ctx, network, pinned)
		}
		ok := false
		defer func() {
			if !ok {
				_ = c.Close()
			}
		}()
		if u.Scheme == "https" {
			tc := tls.Client(c, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()})
			if err := tc.HandshakeContext(ctx); err != nil {
				return nil, errors.New("fixed egress route TLS failed")
			}
			c = tc
		}
		deadline := time.Now().Add(15 * time.Second)
		if d, has := ctx.Deadline(); has && d.Before(deadline) {
			deadline = d
		}
		_ = c.SetDeadline(deadline)
		req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: pinned}, Host: pinned, Header: make(http.Header)}
		if u.User != nil {
			password, _ := u.User.Password()
			req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+password)))
		}
		if req.Write(c) != nil {
			return nil, errors.New("fixed egress CONNECT failed")
		}
		reader := bufio.NewReader(c)
		resp, err := http.ReadResponse(reader, req)
		if err != nil {
			return nil, errors.New("fixed egress CONNECT refused")
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, errors.New("fixed egress CONNECT refused")
		}
		_ = c.SetDeadline(time.Time{})
		ok = true
		return &bufferedConn{Conn: c, reader: reader}, nil
	}, nil
}
