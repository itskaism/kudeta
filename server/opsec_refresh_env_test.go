// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import "testing"

// Direct-approved deployments must not log a false refresh failure because the
// executor socket is absent outside a session.
func TestOpsecRefreshEnvAddsOfflineForDirectDeployments(t *testing.T) {
	env := opsecRefreshEnv([]string{"KUDETA_EGRESS_ALLOW_DIRECT=1"}, "/d", "/d/p.txt")
	found := false
	for _, entry := range env {
		if entry == "KUDETA_EXECUTOR_OFFLINE=1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("offline marker missing: %v", env)
	}
}

func TestOpsecRefreshEnvKeepsSocketMode(t *testing.T) {
	env := opsecRefreshEnv([]string{"KUDETA_EGRESS_ALLOW_DIRECT=1", "KUDETA_EGRESS_SOCKET=/tmp/s"}, "/d", "/d/p.txt")
	for _, entry := range env {
		if entry == "KUDETA_EXECUTOR_OFFLINE=1" {
			t.Fatalf("socket mode marked offline: %v", env)
		}
	}
}

func TestOpsecRefreshEnvWithoutDirectApproval(t *testing.T) {
	env := opsecRefreshEnv(nil, "/d", "/d/p.txt")
	for _, entry := range env {
		if entry == "KUDETA_EXECUTOR_OFFLINE=1" {
			t.Fatalf("offline set without direct approval: %v", env)
		}
	}
}
