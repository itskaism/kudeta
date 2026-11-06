// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import "testing"

// The status strip must mirror the order PoolProfiles runs: active first, then
// descending priority, with equal priorities staying in their incoming (id)
// order.

func TestSortPoolStatusMatchesChainOrder(t *testing.T) {
	rows := []LLMPoolMemberStatus{
		{ProfileID: "1", Name: "low", Priority: 0},
		{ProfileID: "2", Name: "active", Priority: 0, Active: true},
		{ProfileID: "3", Name: "high", Priority: 10},
		{ProfileID: "4", Name: "mid-a", Priority: 5},
		{ProfileID: "5", Name: "mid-b", Priority: 5},
	}
	sortPoolStatus(rows)
	want := []string{"active", "high", "mid-a", "mid-b", "low"}
	for i, name := range want {
		if rows[i].Name != name {
			got := make([]string, len(rows))
			for j, row := range rows {
				got[j] = row.Name
			}
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestActiveProfileHeadsStatusList(t *testing.T) {
	rows := []LLMPoolMemberStatus{
		{ProfileID: "1", Name: "loud", Priority: 999},
		{ProfileID: "2", Name: "active", Priority: -5, Active: true},
	}
	sortPoolStatus(rows)
	if rows[0].Name != "active" {
		t.Fatalf("head = %q, want the active profile regardless of priority", rows[0].Name)
	}
}
