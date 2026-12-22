// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"net"
	"testing"
)

func TestIsInternalIPBlocks6to4TeredoAndSIIT(t *testing.T) {
	blocked := []string{
		"2002:a9fe:a9fe::",                   // 6to4 wrapping 169.254.169.254
		"2002:7f00:0001::1",                  // 6to4 wrapping 127.0.0.1
		"2001:0:4136:e378:8000:63bf:5601:5601", // Teredo wrapping 169.254.169.254
		"::ffff:0:169.254.169.254",           // SIIT wrapping 169.254.169.254
		"fd00:ec2::254",                      // AWS EC2 IPv6 IMDS
		"169.254.170.2",                      // AWS ECS task metadata
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("failed to parse test IP %q", raw)
		}
		if !isInternalIP(ip) {
			t.Errorf("isInternalIP(%s) = false, want true", raw)
		}
	}
	if isInternalIP(net.ParseIP("2606:4700::1111")) {
		t.Error("public IPv6 2606:4700::1111 was unexpectedly treated as internal")
	}
}
