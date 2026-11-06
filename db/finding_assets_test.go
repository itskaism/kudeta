// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func seedAsset(t *testing.T, d *DB, kind string, columns map[string]any) int64 {
	t.Helper()
	names := []string{"type"}
	values := []any{kind}
	placeholders := []string{"$1"}
	for name, value := range columns {
		values = append(values, value)
		names = append(names, name)
		placeholders = append(placeholders, "$"+strconv.Itoa(len(values)))
	}
	var id int64
	query := "INSERT INTO assets(" + strings.Join(names, ",") + ") VALUES (" +
		strings.Join(placeholders, ",") + ") RETURNING id"
	if err := d.QueryRow(query, values...).Scan(&id); err != nil {
		t.Fatalf("seed %s asset: %v", kind, err)
	}
	return id
}

func treeNode(tree *FindingAssetTree, key string) *FindingAssetNode {
	for i := range tree.Nodes {
		if tree.Nodes[i].Key == key {
			return &tree.Nodes[i]
		}
	}
	return nil
}

func TestIsIPLiteral(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "10.1.2.3", "::1", "2001:db8::1"} {
		if !isIPLiteral(host) {
			t.Fatalf("%q not detected", host)
		}
	}
	for _, host := range []string{"", "example.com", "1.2.3", "1.2.3.4.5", "1.a.3.4"} {
		if isIPLiteral(host) {
			t.Fatalf("%q wrongly detected", host)
		}
	}
	if got := assetIDContainments([]int64{4, 9}); len(got) != 2 || got[0] != "[4]" || got[1] != "[9]" {
		t.Fatalf("containments: %v", got)
	}
}

func TestBuildFindingAssetTree(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("asset tree", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)

	root := fmt.Sprintf("tree-%d.example", time.Now().UnixNano())
	sub := "api." + root
	rootID := seedAsset(t, d, "root_domain", map[string]any{"domain": root, "root_domain": root})
	subID := seedAsset(t, d, "subdomain", map[string]any{"domain": sub, "root_domain": root})
	serviceID := seedAsset(t, d, "service", map[string]any{
		"domain": sub, "root_domain": root, "url": "https://" + sub, "port": 443, "service_type": "http",
	})
	endpointID := seedAsset(t, d, "endpoint", map[string]any{
		"domain": sub, "root_domain": root, "url": "https://" + sub + "/admin", "port": 443, "method": "GET",
	})
	seedAsset(t, d, "service", map[string]any{
		"domain": sub, "root_domain": root, "url": "http://" + sub + ":8080", "port": 8080, "service_type": "http",
	})
	defer d.Exec(`DELETE FROM assets WHERE root_domain=$1`, root)
	defer d.DeleteFindingsByTask(task.ID)

	if _, err := d.AddFinding(task.ID, 0, "XSS", "leaf", SeverityHigh, "s", "e", "w", []int64{endpointID}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddFinding(task.ID, 0, "Info", "service", SeverityLow, "s", "e", "w", []int64{serviceID}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddFinding(task.ID, 0, "Misc", "orphan", SeverityMedium, "s", "e", "w", []int64{999000111}); err != nil {
		t.Fatal(err)
	}

	tree, err := d.BuildFindingAssetTree(FindingFilter{TaskID: strconv.FormatInt(task.ID, 10)})
	if err != nil {
		t.Fatal(err)
	}
	if tree.FindingTotal != 3 {
		t.Fatalf("finding total: %d", tree.FindingTotal)
	}
	rootNode, subNode := treeNode(tree, assetKey(rootID)), treeNode(tree, assetKey(subID))
	serviceNode, endpointNode := treeNode(tree, assetKey(serviceID)), treeNode(tree, assetKey(endpointID))
	for name, node := range map[string]*FindingAssetNode{"root": rootNode, "sub": subNode, "service": serviceNode, "endpoint": endpointNode} {
		if node == nil {
			t.Fatalf("%s missing", name)
		}
	}
	if endpointNode.Parent != serviceNode.Key || serviceNode.Parent != subNode.Key || subNode.Parent != rootNode.Key || rootNode.Parent != "" {
		t.Fatalf("chain: %q %q %q %q", endpointNode.Parent, serviceNode.Parent, subNode.Parent, rootNode.Parent)
	}
	if rootNode.Total != 2 || rootNode.High != 1 || rootNode.Low != 1 || rootNode.Self != 0 {
		t.Fatalf("root aggregate: %+v", rootNode)
	}
	if serviceNode.Total != 2 || serviceNode.Self != 1 || endpointNode.Total != 1 || endpointNode.Self != 1 {
		t.Fatalf("service/endpoint: %+v %+v", serviceNode, endpointNode)
	}
	for _, node := range tree.Nodes {
		if node.Label == "http://"+sub+":8080" {
			t.Fatalf("unmatched asset entered the tree: %+v", node)
		}
	}
	if none := treeNode(tree, FindingUnassignedAsset); none == nil || none.Total != 1 || none.Medium != 1 {
		t.Fatalf("unlinked bucket: %+v", none)
	}
}

func TestFindingAssetScopeFilter(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("asset scope", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	root := fmt.Sprintf("scope-%d.example", time.Now().UnixNano())
	other := fmt.Sprintf("other-%d.example", time.Now().UnixNano())
	sub := "api." + root
	defer d.Exec(`DELETE FROM assets WHERE root_domain=ANY($1::text[])`, []string{root, other})
	defer d.DeleteFindingsByTask(task.ID)

	rootID := seedAsset(t, d, "root_domain", map[string]any{"domain": root, "root_domain": root})
	subID := seedAsset(t, d, "subdomain", map[string]any{"domain": sub, "root_domain": root})
	otherID := seedAsset(t, d, "root_domain", map[string]any{"domain": other, "root_domain": other})
	_, _ = d.AddFinding(task.ID, 0, "A", "sub", SeverityHigh, "s", "e", "w", []int64{subID})
	_, _ = d.AddFinding(task.ID, 0, "B", "other", SeverityHigh, "s", "e", "w", []int64{otherID})
	_, _ = d.AddFinding(task.ID, 0, "C", "none", SeverityHigh, "s", "e", "w", nil)
	_, _ = d.AddFinding(task.ID, 0, "D", "deleted asset", SeverityHigh, "s", "e", "w", []int64{999000333})

	base := FindingFilter{TaskID: strconv.FormatInt(task.ID, 10)}
	for _, tc := range []struct {
		name  string
		scope string
		want  int
	}{
		{"subtree", assetKey(rootID), 1},
		{"leaf", assetKey(subID), 1},
		{"other tree", assetKey(otherID), 1},
		{"unlinked", FindingUnassignedAsset, 2},
		{"absent node", "a:999000222", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			f.AssetScope = " " + tc.scope + " "
			items, total, err := d.ListFindingsPage(f, 1, 50)
			if err != nil || total != tc.want || len(items) != tc.want {
				t.Fatalf("items=%d total=%d err=%v", len(items), total, err)
			}
		})
	}
	if _, total, err := d.ListFindingsPage(base, 1, 50); err != nil || total != 4 {
		t.Fatalf("unscoped: %d %v", total, err)
	}
	tree, err := d.BuildFindingAssetTree(base)
	if err != nil {
		t.Fatal(err)
	}
	if none := treeNode(tree, FindingUnassignedAsset); none == nil || none.Total != 2 {
		t.Fatalf("bucket must match the filter: %+v", none)
	}
	exported, err := d.ListFindingsForExport(FindingFilter{TaskID: base.TaskID, AssetScope: assetKey(rootID)}, nil)
	if err != nil || len(exported) != 1 {
		t.Fatalf("export scope: %d %v", len(exported), err)
	}
}

func TestFindingAssetTreeTruncationAndCompanies(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("asset truncate", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	root := fmt.Sprintf("truncate-%d.example", time.Now().UnixNano())
	defer d.Exec(`DELETE FROM assets WHERE root_domain=$1`, root)
	defer d.DeleteFindingsByTask(task.ID)
	var companyID int64
	if err := d.QueryRow(`INSERT INTO companies(nkey,name) VALUES($1,'Acme') RETURNING id`, root).Scan(&companyID); err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM companies WHERE id=$1`, companyID)

	rootID := seedAsset(t, d, "root_domain", map[string]any{"domain": root, "root_domain": root, "company_id": companyID})
	sub := "api." + root
	subID := seedAsset(t, d, "subdomain", map[string]any{"domain": sub, "root_domain": root})
	for i := range 4 {
		serviceID := seedAsset(t, d, "service", map[string]any{
			"domain": sub, "root_domain": root, "url": fmt.Sprintf("https://%s/%d", sub, i), "port": 443,
		})
		_, err := d.AddFinding(task.ID, 0, "X", "s", SeverityHigh, "s", "e", "w", []int64{serviceID})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = d.AddFinding(task.ID, 0, "Y", "root", SeverityLow, "s", "e", "w", []int64{rootID})
	if err != nil {
		t.Fatal(err)
	}

	filter := FindingFilter{TaskID: strconv.FormatInt(task.ID, 10)}
	full, err := d.buildFindingAssetTree(filter, 0)
	if err != nil {
		t.Fatal(err)
	}
	if full.Truncated {
		t.Fatal("unlimited build truncated")
	}
	var companySeen bool
	for _, node := range full.Nodes {
		if node.Kind == "company" {
			companySeen = node.Key == companyKey(companyID) && node.Label == "Acme"
		}
	}
	if !companySeen {
		t.Fatalf("company node missing: %+v", full.Nodes)
	}
	if node := treeNode(full, assetKey(subID)); node == nil || node.Parent != assetKey(rootID) {
		t.Fatalf("subdomain parent: %+v", node)
	}

	small, err := d.buildFindingAssetTree(filter, len(full.Nodes)-1)
	if err != nil {
		t.Fatal(err)
	}
	if !small.Truncated || len(small.DroppedKinds) != 2 ||
		small.DroppedKinds[0] != "endpoint" || small.DroppedKinds[1] != "service" {
		t.Fatalf("truncation: %+v", small)
	}
	for _, node := range small.Nodes {
		if node.Kind == "service" {
			t.Fatalf("service survived truncation: %+v", node)
		}
	}
	if root := treeNode(small, assetKey(rootID)); root == nil || root.Total != 5 {
		t.Fatalf("counts lost on truncation: %+v", root)
	}
}

func TestFindingAssetTreeSynthesizedRoot(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("synthetic root", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	root := fmt.Sprintf("orphan-root-%d.example", time.Now().UnixNano())
	sub := "api." + root
	subID := seedAsset(t, d, "subdomain", map[string]any{"domain": sub, "root_domain": root})
	defer d.Exec(`DELETE FROM assets WHERE id=$1`, subID)
	defer d.DeleteFindingsByTask(task.ID)
	if _, err := d.AddFinding(task.ID, 0, "X", "s", SeverityHigh, "s", "e", "w", []int64{subID}); err != nil {
		t.Fatal(err)
	}
	tree, err := d.BuildFindingAssetTree(FindingFilter{TaskID: strconv.FormatInt(task.ID, 10)})
	if err != nil {
		t.Fatal(err)
	}
	rootNode := treeNode(tree, "r:"+root)
	if rootNode == nil || rootNode.Kind != "root_domain" || rootNode.Total != 1 {
		t.Fatalf("synthetic root: %+v", tree.Nodes)
	}
	if node := treeNode(tree, assetKey(subID)); node == nil || node.Parent != rootNode.Key {
		t.Fatalf("subdomain parent: %+v", node)
	}
}
