package egress

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestLiteralIPThroughGateway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	_, client := gatewayClient(t, Options{
		Policy: testPolicy(t, "allow "+u.Hostname()+"\n"),
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	})
	if status, body := response(t, client, "GET", srv.URL+"/x"); status != 200 || body != "ok" {
		t.Fatalf("literal ip = %d %q", status, body)
	}
}
