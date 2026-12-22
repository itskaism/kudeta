// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"net"
	"testing"
)

func TestIsBlockedDialIPBlocksTranslatedAndIPv6Metadata(t *testing.T) {
	blocked := []string{
		"fd00:ec2::254",                        // AWS EC2 IPv6 IMDS
		"169.254.170.2",                        // AWS ECS metadata
		"100.100.100.200",                      // Alibaba Cloud metadata / CGNAT
		"0.0.0.1",                              // "this" network
		"2002:a9fe:a9fe::",                     // 6to4 -> 169.254.169.254
		"2002:7f00:0001::1",                    // 6to4 -> 127.0.0.1
		"64:ff9b::169.254.169.254",             // NAT64 -> 169.254.169.254
		"64:ff9b::127.0.0.1",                   // NAT64 -> 127.0.0.1
		"64:ff9b:1::1",                         // Local NAT64
		"2001:0:4136:e378:8000:63bf:5601:5601", // Teredo -> 169.254.169.254
		"::ffff:0:169.254.169.254",             // SIIT -> 169.254.169.254
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("failed to parse %q", raw)
		}
		if !isBlockedDialIP(ip) {
			t.Errorf("isBlockedDialIP(%s) = false, want true", raw)
		}
	}
	// Public addresses and RFC1918 intranet relays remain allowed.
	for _, raw := range []string{"8.8.8.8", "10.0.0.5", "192.168.1.10", "2606:4700::1111"} {
		if isBlockedDialIP(net.ParseIP(raw)) {
			t.Errorf("isBlockedDialIP(%s) = true, want false", raw)
		}
	}
}

func TestFilterValidateRejectsNonPositiveIDs(t *testing.T) {
	if err := (Filter{TaskIDs: []int64{1, 2}, AssetIDs: []int64{5}}).Validate(); err != nil {
		t.Fatalf("valid filter rejected: %v", err)
	}
	if err := (Filter{TaskIDs: []int64{0}}).Validate(); err == nil {
		t.Fatal("zero task_id filter was accepted")
	}
	if err := (Filter{TaskIDs: []int64{-3}}).Validate(); err == nil {
		t.Fatal("negative task_id filter was accepted")
	}
	if err := (Filter{AssetIDs: []int64{0}}).Validate(); err == nil {
		t.Fatal("zero asset_id filter was accepted")
	}
}
