// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"regexp"
	"testing"
)

// The built-in delete-endpoint rule sees the whole tool_input JSON, so the
// fixtures are JSON too. The verb must be followed by a separator so read-only
// paths such as /delivery and /details stay out.
func TestDeleteEndpointPathPattern(t *testing.T) {
	re := regexp.MustCompile(deleteEndpointPathPattern)
	hit := []string{
		`{"command":"curl -s 'http://t.com/api/user/delete?id=1'"}`,
		`{"command":"curl -X POST http://t.com/admin/delete -d id=1"}`,
		`{"command":"curl 'http://t.com/api/deleteAll'"}`,
		`{"command":"curl 'http://t.com/api/delete_user?id=1'"}`,
		`{"command":"curl 'http://t.com/api/delete-user?id=1'"}`,
		`{"url":"http://t.com/api/remove?id=1"}`,
		`{"command":"curl http://t.com/files/unlink/3"}`,
		`{"command":"curl http://t.com/api/del?id=2"}`,
		`{"command":"curl -X POST http://t/v1/erase"}`,
		`{"command":"curl http://t/admin/destroyAll"}`,
	}
	for _, subject := range hit {
		if !re.MatchString(subject) {
			t.Errorf("missed delete endpoint: %s", subject)
		}
	}
	miss := []string{
		`{"command":"curl 'http://t.com/api/delivery?id=1'"}`,
		`{"command":"curl 'http://t.com/order/details'"}`,
		`{"command":"curl 'http://t.com/api/delta/sync'"}`,
		`{"command":"curl 'http://t.com/user/delegate'"}`,
		`{"command":"curl 'http://delete.example.com/'"}`,
		`{"command":"curl 'http://t.com/remote/status'"}`,
		`{"command":"nmap -p80 10.0.0.1"}`,
	}
	for _, subject := range miss {
		if re.MatchString(subject) {
			t.Errorf("false interception: %s", subject)
		}
	}
}
