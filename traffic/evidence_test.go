// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadEvidenceInline(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.record(newFlow("evidence.example.com", "POST", "/v1", []byte("request body"), []byte("response body")))

	var seen []string
	err := tr.ReadEvidence(context.Background(), []string{onlyExchangeID(t, tr)}, func(e EvidenceExchange) error {
		request, err := io.ReadAll(e.Request)
		if err != nil {
			return err
		}
		response, err := io.ReadAll(e.Response)
		if err != nil {
			return err
		}
		if e.ReqLen != int64(len(request)) || e.RespLen != int64(len(response)) {
			t.Fatalf("lengths %d/%d do not match bodies %d/%d", e.ReqLen, e.RespLen, len(request), len(response))
		}
		if !strings.Contains(e.ReqHead, "POST /v1 HTTP/1.1") || !strings.Contains(e.ReqHead, "Host: evidence.example.com") {
			t.Fatalf("request head=%q", e.ReqHead)
		}
		if !strings.Contains(e.RespHead, "HTTP 200") {
			t.Fatalf("response head=%q", e.RespHead)
		}
		seen = append(seen, string(request), string(response))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "request body" || seen[1] != "response body" {
		t.Fatalf("seen=%q", seen)
	}
}

func TestReadEvidenceBlobReaders(t *testing.T) {
	tr, _ := openTraffic(t)
	big := []byte(strings.Repeat("E", maxInlineBody+7))
	tr.record(newFlow("evidence.example.com", "GET", "/big", nil, big, withResponseType("application/sql")))
	var hash string
	if err := tr.DB().QueryRow(`SELECT resp_blob FROM exchange_bodies`).Scan(&hash); err != nil {
		t.Fatal(err)
	}

	err := tr.ReadEvidence(context.Background(), []string{onlyExchangeID(t, tr)}, func(e EvidenceExchange) error {
		if e.RespHash != hash || e.ReqHash != "" {
			t.Fatalf("hashes req=%q resp=%q", e.ReqHash, e.RespHash)
		}
		response, err := io.ReadAll(e.Response)
		if err == nil && string(response) != string(big) {
			t.Fatalf("blob reader returned %d bytes", len(response))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadEvidenceLegacySplit(t *testing.T) {
	tr, dir := openTraffic(t)
	rel := writeLegacyExchange(t, tr, dir, "1-0001", "legacy-evidence.example", "legacy body text")
	var gotReq, gotResp string
	err := tr.ReadEvidence(context.Background(), []string{"1-0001"}, func(e EvidenceExchange) error {
		request, err := io.ReadAll(e.Request)
		if err != nil {
			return err
		}
		response, err := io.ReadAll(e.Response)
		if err != nil {
			return err
		}
		gotReq, gotResp = string(request), string(response)
		if !strings.Contains(e.ReqHead, "Host: legacy-evidence.example") {
			t.Fatalf("head=%q", e.ReqHead)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotReq != "" || gotResp != "legacy body text" {
		t.Fatalf("request=%q response=%q", gotReq, gotResp)
	}
	if rel == "" {
		t.Fatal("empty rel")
	}
}

func TestReadEvidenceRejectsTraversalPath(t *testing.T) {
	tr, _ := openTraffic(t)
	if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES('escape',1,'h','GET','/','http://h/',200,'text/plain',0,0,'../escape')`); err != nil {
		t.Fatal(err)
	}
	err := tr.ReadEvidence(context.Background(), []string{"escape"}, func(EvidenceExchange) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "invalid legacy traffic path") {
		t.Fatalf("err=%v", err)
	}
}

func TestReadEvidenceErrors(t *testing.T) {
	tr, _ := openTraffic(t)
	if err := tr.ReadEvidence(context.Background(), []string{"missing"}, func(EvidenceExchange) error { return nil }); err == nil {
		t.Fatal("unknown id must error")
	}

	tr.record(newFlow("evidence.example.com", "GET", "/x", nil, []byte("ok")))
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tr.ReadEvidence(cancelled, []string{onlyExchangeID(t, tr)}, func(EvidenceExchange) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled err=%v", err)
	}

	consumerErr := errors.New("consumer stop")
	if err := tr.ReadEvidence(context.Background(), []string{onlyExchangeID(t, tr)}, func(EvidenceExchange) error { return consumerErr }); !errors.Is(err, consumerErr) {
		t.Fatalf("consumer err=%v", err)
	}
	if err := (*Traffic)(nil).ReadEvidence(context.Background(), nil, nil); err == nil {
		t.Fatal("nil receiver must error")
	}
}

func TestReadEvidenceMissingBlob(t *testing.T) {
	tr, dir := openTraffic(t)
	tr.record(newFlow("evidence.example.com", "GET", "/big", nil,
		[]byte(strings.Repeat("E", maxInlineBody+1)), withResponseType("application/sql")))
	var hash string
	if err := tr.DB().QueryRow(`SELECT resp_blob FROM exchange_bodies`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "_blobs", "sha256", hash[:2], hash+".bin")); err != nil {
		t.Fatal(err)
	}
	if err := tr.ReadEvidence(context.Background(), []string{onlyExchangeID(t, tr)}, func(EvidenceExchange) error { return nil }); err == nil {
		t.Fatal("missing blob must error")
	}
}

func TestSplitLegacyEvidenceWithoutBlankLine(t *testing.T) {
	head, body, err := splitLegacyEvidence(strings.NewReader("HTTP 200\nkey: value\n"))
	if err != nil {
		t.Fatal(err)
	}
	if head != "HTTP 200\nkey: value\n" {
		t.Fatalf("head=%q", head)
	}
	if raw, _ := io.ReadAll(body); len(raw) != 0 {
		t.Fatalf("body=%q", raw)
	}
	if _, _, err := splitLegacyEvidence(strings.NewReader(strings.Repeat("x", 1<<20+1))); err == nil {
		t.Fatal("oversized head must error")
	}
}

func TestEvidenceLegacyMissingBodyRow(t *testing.T) {
	tr, _ := openTraffic(t)
	// A legacy row whose path directory does not exist surfaces the open error.
	if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES('ghost',1,'h','GET','/','http://h/',200,'text/plain',0,0,'ghost/GET/1')`); err != nil {
		t.Fatal(err)
	}
	if err := tr.ReadEvidence(context.Background(), []string{"ghost"}, func(EvidenceExchange) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err=%v", err)
	}
}

func TestEvidenceBodyRowWithoutExchange(t *testing.T) {
	tr, _ := openTraffic(t)
	if _, err := tr.DB().Exec(`INSERT INTO exchange_bodies(id,req_head,resp_head) VALUES('orphan','a','b')`); err != nil {
		t.Fatal(err)
	}
	if err := tr.ReadEvidence(context.Background(), []string{"orphan"}, func(EvidenceExchange) error { return nil }); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("err=%v", err)
	}
}
