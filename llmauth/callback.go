// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	callbackReadHeaderTimeout = 5 * time.Second
	callbackShutdownTimeout   = 2 * time.Second
)

// LoopbackCallbackResult carries the parsed query parameters from a single
// OAuth browser redirect delivered to a local loopback listener.
type LoopbackCallbackResult struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
	RawURL           string
}

// LoopbackCallback represents a live one-shot HTTP callback listener bound
// strictly to a loopback interface.
type LoopbackCallback struct {
	Addr   string
	URL    string
	server *http.Server
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// Done is closed once the callback server has stopped listening.
func (l *LoopbackCallback) Done() <-chan struct{} {
	if l == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return l.done
}

// Close shuts down the callback listener immediately. Safe to call repeatedly.
func (l *LoopbackCallback) Close() error {
	if l == nil {
		return nil
	}
	var shutdownErr error
	l.once.Do(func() {
		if l.cancel != nil {
			l.cancel()
		}
		if l.server != nil {
			ctx, cancel := context.WithTimeout(context.Background(), callbackShutdownTimeout)
			defer cancel()
			err := l.server.Shutdown(ctx)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				shutdownErr = err
			}
		}
	})
	<-l.done
	return shutdownErr
}

// ParseLoopbackRedirectURI reports whether redirectURI targets an HTTP loopback
// address with an explicit port and returns the normalized listen address and
// callback path.
func ParseLoopbackRedirectURI(redirectURI string) (listenAddr, callbackPath string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(redirectURI))
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return "", "", false
	}
	host := u.Hostname()
	portStr := u.Port()
	if host == "" || portStr == "" {
		return "", "", false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", "", false
	}
	normHost, err := normalizeLoopbackHost(host)
	if err != nil {
		return "", "", false
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	return net.JoinHostPort(normHost, portStr), path, true
}

func normalizeLoopbackHost(host string) (string, error) {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" || h == "0.0.0.0" || h == "::" || h == "*" {
		return "", errors.New("loopback callback refuses wildcard or empty bind host")
	}
	if h == "localhost" {
		return "127.0.0.1", nil
	}
	ip := net.ParseIP(h)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("loopback callback requires a loopback address, got %q", host)
	}
	return ip.String(), nil
}

func validateLoopbackListenAddr(listenAddr string) (string, error) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil {
		return "", fmt.Errorf("invalid loopback listen address %q: %w", listenAddr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", fmt.Errorf("invalid loopback port %q", portStr)
	}
	normHost, err := normalizeLoopbackHost(host)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(normHost, portStr), nil
}

// StartLoopbackCallback binds a one-shot HTTP listener strictly on a loopback
// address, verifies OAuth state in constant time, invokes onCode at most once,
// responds with a minimal CSP-locked HTML page, and shuts down immediately
// after the callback or when ctx is cancelled.
func StartLoopbackCallback(
	ctx context.Context,
	listenAddr string,
	callbackPath string,
	expectedState string,
	onCode func(LoopbackCallbackResult),
) (*LoopbackCallback, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normAddr, err := validateLoopbackListenAddr(listenAddr)
	if err != nil {
		return nil, err
	}
	path := strings.TrimSpace(callbackPath)
	if path == "" {
		path = "/"
	} else if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	ln, err := net.Listen("tcp", normAddr)
	if err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	cb := &LoopbackCallback{
		Addr:   ln.Addr().String(),
		URL:    "http://" + ln.Addr().String() + path,
		cancel: cancel,
		done:   make(chan struct{}),
	}

	var deliverOnce sync.Once
	triggerShutdown := func() {
		go func() {
			_ = cb.Close()
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			writeCallbackHTML(w, http.StatusNotFound, "Not found", "Unknown callback path.")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeCallbackHTML(w, http.StatusMethodNotAllowed, "Method not allowed", "Expected GET callback.")
			return
		}

		q := r.URL.Query()
		oauthErr := strings.TrimSpace(q.Get("error"))
		oauthErrDesc := strings.TrimSpace(q.Get("error_description"))
		code := strings.TrimSpace(q.Get("code"))
		gotState := strings.TrimSpace(q.Get("state"))

		if oauthErr != "" {
			if expectedState != "" && gotState != "" &&
				subtle.ConstantTimeCompare([]byte(expectedState), []byte(gotState)) != 1 {
				writeCallbackHTML(w, http.StatusBadRequest, "State mismatch", "OAuth state mismatch; start a fresh sign-in session.")
				return
			}
			msg := "Authorization was denied (" + oauthErr + ")."
			if oauthErrDesc != "" {
				msg += " " + oauthErrDesc
			}
			writeCallbackHTML(w, http.StatusBadRequest, "Sign-in declined", msg)
			deliverOnce.Do(func() {
				if onCode != nil {
					onCode(LoopbackCallbackResult{
						State:            gotState,
						Error:            oauthErr,
						ErrorDescription: oauthErrDesc,
						RawURL:           "http://" + cb.Addr + r.URL.RequestURI(),
					})
				}
				triggerShutdown()
			})
			return
		}

		if expectedState != "" {
			if subtle.ConstantTimeCompare([]byte(expectedState), []byte(gotState)) != 1 {
				writeCallbackHTML(w, http.StatusBadRequest, "State mismatch", "Invalid or mismatched OAuth state.")
				return
			}
		}

		if code == "" {
			writeCallbackHTML(w, http.StatusBadRequest, "Missing code", "Authorization code parameter is missing.")
			return
		}

		accepted := false
		deliverOnce.Do(func() {
			accepted = true
			if onCode != nil {
				onCode(LoopbackCallbackResult{
					Code:   code,
					State:  gotState,
					RawURL: "http://" + cb.Addr + r.URL.RequestURI(),
				})
			}
		})
		if !accepted {
			writeCallbackHTML(w, http.StatusGone, "Already completed", "Sign-in was already received — you may close this window.")
			return
		}

		writeCallbackHTML(w, http.StatusOK, "Sign-in received", "Sign-in received — you may close this window.")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		triggerShutdown()
	})

	cb.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: callbackReadHeaderTimeout,
	}

	go func() {
		defer close(cb.done)
		_ = cb.server.Serve(ln)
	}()

	go func() {
		select {
		case <-runCtx.Done():
			_ = cb.Close()
		case <-cb.done:
			cancel()
		}
	}()

	return cb, nil
}

func writeCallbackHTML(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w,
		"<!doctype html><html><head><meta charset=\"utf-8\"><title>%s</title></head><body><h1>%s</h1><p>%s</p></body></html>",
		html.EscapeString(title),
		html.EscapeString(title),
		html.EscapeString(body),
	)
}
