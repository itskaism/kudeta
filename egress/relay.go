// SPDX-License-Identifier: AGPL-3.0-or-later
package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
)

// Relay accepts only loopback TCP and connects only to one preselected Unix
// socket. It cannot turn a command argument into a destination connection.
func Relay(ctx context.Context, listener net.Listener, socket string) error {
	tcp, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		return errors.New("executor relay must bind loopback")
	}
	if !filepath.IsAbs(socket) {
		return errors.New("executor relay requires an absolute Unix socket")
	}
	ctx, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	connections := map[net.Conn]struct{}{}
	var workers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
			mu.Lock()
			for c := range connections {
				_ = c.Close()
			}
			mu.Unlock()
		case <-done:
		}
	}()
	defer func() {
		cancel()
		_ = listener.Close()
		mu.Lock()
		for c := range connections {
			_ = c.Close()
		}
		mu.Unlock()
		workers.Wait()
		close(done)
	}()
	for {
		client, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		mu.Lock()
		connections[client] = struct{}{}
		mu.Unlock()
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { _ = client.Close(); mu.Lock(); delete(connections, client); mu.Unlock() }()
			upstream, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
			if err != nil {
				return
			}
			mu.Lock()
			connections[upstream] = struct{}{}
			mu.Unlock()
			defer func() { _ = upstream.Close(); mu.Lock(); delete(connections, upstream); mu.Unlock() }()
			copied := make(chan struct{})
			go func() {
				_, _ = io.Copy(upstream, client)
				if c, ok := upstream.(*net.UnixConn); ok {
					_ = c.CloseWrite()
				}
				close(copied)
			}()
			_, _ = io.Copy(client, upstream)
			_ = client.Close()
			_ = upstream.Close()
			<-copied
		}()
	}
}
