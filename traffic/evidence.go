// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// EvidenceExchange exposes complete request and response bodies during the
// callback. The readers are closed before the writer lock is released, so a host
// deletion cannot remove a blob between its lookup and the copy.
type EvidenceExchange struct {
	ID, URL, Method, ContentType string
	TS                           int64
	Status                       int
	ReqHead, RespHead            string
	ReqLen, RespLen              int64
	ReqHash, RespHash            string
	Request, Response            io.Reader
}

// ReadEvidence hands each exchange to consume in order.
func (t *Traffic) ReadEvidence(ctx context.Context, ids []string, consume func(EvidenceExchange) error) error {
	if t == nil {
		return errors.New("traffic recording store unavailable")
	}
	t.Flush()
	t.wmu.Lock()
	defer t.wmu.Unlock()
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := t.readEvidence(id, consume); err != nil {
			return fmt.Errorf("traffic %s: %w", id, err)
		}
	}
	return nil
}

func (t *Traffic) readEvidence(id string, consume func(EvidenceExchange) error) error {
	exchange := EvidenceExchange{ID: id}
	var legacy string
	if err := t.db.QueryRow(`SELECT ts,url,method,status,content_type,req_len,resp_len,path FROM exchanges WHERE id=?`, id).
		Scan(&exchange.TS, &exchange.URL, &exchange.Method, &exchange.Status, &exchange.ContentType, &exchange.ReqLen, &exchange.RespLen, &legacy); err != nil {
		return err
	}

	var requestBody, responseBody []byte
	var reqBlob, respBlob sql.NullString
	err := t.db.QueryRow(`SELECT req_head,req_body,req_blob,resp_head,resp_body,resp_blob FROM exchange_bodies WHERE id=?`, id).
		Scan(&exchange.ReqHead, &requestBody, &reqBlob, &exchange.RespHead, &responseBody, &respBlob)
	if errors.Is(err, sql.ErrNoRows) && legacy != "" {
		if !filepath.IsLocal(legacy) {
			return errors.New("invalid legacy traffic path")
		}
		requestFile, err := os.Open(filepath.Join(t.dir, legacy, "request.http"))
		if err != nil {
			return err
		}
		defer requestFile.Close()
		responseFile, err := os.Open(filepath.Join(t.dir, legacy, "response.http"))
		if err != nil {
			return err
		}
		defer responseFile.Close()
		exchange.ReqHead, exchange.Request, err = splitLegacyEvidence(requestFile)
		if err != nil {
			return err
		}
		exchange.RespHead, exchange.Response, err = splitLegacyEvidence(responseFile)
		if err != nil {
			return err
		}
		return consume(exchange)
	}
	if err != nil {
		return err
	}

	exchange.Request = bytes.NewReader(requestBody)
	exchange.Response = bytes.NewReader(responseBody)
	if reqBlob.Valid && reqBlob.String != "" {
		file, _, err := t.Blob(reqBlob.String)
		if err != nil {
			return err
		}
		defer file.Close()
		exchange.Request = file
		exchange.ReqHash = reqBlob.String
	}
	if respBlob.Valid && respBlob.String != "" {
		file, _, err := t.Blob(respBlob.String)
		if err != nil {
			return err
		}
		defer file.Close()
		exchange.Response = file
		exchange.RespHash = respBlob.String
	}
	return consume(exchange)
}

// splitLegacyEvidence separates a legacy raw file into its head and a reader for
// the body that follows the blank line.
func splitLegacyEvidence(r io.Reader) (string, io.Reader, error) {
	buffered := bufio.NewReader(r)
	var head strings.Builder
	for {
		line, err := buffered.ReadString('\n')
		if line == "\n" || line == "\r\n" {
			return head.String(), buffered, nil
		}
		head.WriteString(line)
		if head.Len() > 1<<20 {
			return "", nil, errors.New("legacy traffic header too large")
		}
		if errors.Is(err, io.EOF) {
			return head.String(), buffered, nil
		}
		if err != nil {
			return "", nil, err
		}
	}
}
