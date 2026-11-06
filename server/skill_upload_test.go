// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestValidSkillName(t *testing.T) {
	for _, n := range []string{"web-recon", "a", "nuclei2", "chinese-skill", "port-scan-x", "japanese-skill"} {
		if !validSkillName(n) {
			t.Errorf("validSkillName(%q) = false", n)
		}
	}
	for _, n := range []string{
		"", "Web-Recon", "-lead", "trail-", "dou--ble", "has space", "chinese skill",
		"dot.name", "a/b", `a\b`, "..", ".", "chinese/skill", "sk\x00ill", "ba‮d",
		strings.Repeat("a", 65), "1abc", "chinese-skill!",
	} {
		if validSkillName(n) {
			t.Errorf("validSkillName(%q) = true", n)
		}
	}
}

func TestSkillRelPath(t *testing.T) {
	ok := map[string]string{
		"SKILL.md":              "SKILL.md",
		"scripts/run.py":        "scripts/run.py",
		"references/notes.md":   "references/notes.md",
		"references/a b.txt":    "references/a b.txt",
		"./SKILL.md":            "SKILL.md",
		"assets/image-1_v2.png": "assets/image-1_v2.png",
	}
	for in, want := range ok {
		got, msg := skillRelPath(in)
		if msg != "" || got != want {
			t.Errorf("skillRelPath(%q) = (%q,%q), want (%q,\"\")", in, got, msg, want)
		}
	}
	for _, in := range []string{
		"", "../etc/passwd", "a/../../b", "/abs/path", "a//b", `..\..\x`,
		"%2e%2e/x", "a\x00b", "chinese\u00a0name.md", "ba‮d.md", "a#b.md", "a?b.md",
		"a:b.md", string([]byte{0xd6, 0xd0}) + ".md",
		strings.Repeat("a", maxSkillPathLen+1),
	} {
		if got, msg := skillRelPath(in); msg == "" {
			t.Errorf("skillRelPath(%q) = (%q,\"\"), want rejection", in, got)
		}
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

type zipFile struct {
	name    string
	body    string
	method  uint16
	nonUTF8 bool
}

func buildZip(t *testing.T, files ...zipFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(zipMethodZstd, zstd.ZipCompressor())
	// Deflate64 has no encoder; tag the entry and never decompress it.
	zw.RegisterCompressor(zipMethodDeflate64, func(w io.Writer) (io.WriteCloser, error) {
		return nopWriteCloser{w}, nil
	})
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: f.method, NonUTF8: f.nonUTF8}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("CreateHeader(%q): %v", f.name, err)
		}
		if _, err := io.WriteString(w, f.body); err != nil {
			t.Fatalf("write %q: %v", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadZip(t *testing.T, skillDir, filename string, data []byte) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/skills/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	(&Server{skillDir: skillDir}).fsUploadSkill(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

const zhSkillMD = "---\nname: chinese-skill\ndescription: test\n---\nbody\n"

func TestUploadSkillZstdAndChineseNames(t *testing.T) {
	dir := t.TempDir()
	data := buildZip(t,
		zipFile{name: "chinese-skill/SKILL.md", body: zhSkillMD, method: zipMethodZstd},
		zipFile{name: "chinese-skill/references/notes doc.md", body: "reference", method: zipMethodZstd},
		zipFile{name: "chinese-skill/scripts/run.py", body: "print(1)", method: zip.Deflate},
	)
	rec, out := uploadZip(t, dir, "chinese-skill.zip", data)
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if out["name"] != "chinese-skill" {
		t.Fatalf("name = %v", out["name"])
	}
	for _, rel := range []string{"SKILL.md", "references/notes doc.md", "scripts/run.py"} {
		if _, err := os.Stat(filepath.Join(dir, "chinese-skill", rel)); err != nil {
			t.Errorf("missing %q: %v", rel, err)
		}
	}
}

func TestUploadSkillGBKNames(t *testing.T) {
	gbk := func(s string) string {
		b, err := simplifiedchinese.GBK.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dir := t.TempDir()
	data := buildZip(t,
		zipFile{name: gbk("chinese-skill/SKILL.md"), body: zhSkillMD, method: zip.Deflate, nonUTF8: true},
		zipFile{name: gbk("chinese-skill/reference-materials.md"), body: "content", method: zip.Deflate, nonUTF8: true},
	)
	rec, out := uploadZip(t, dir, "skill.zip", data)
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if out["name"] != "chinese-skill" {
		t.Fatalf("name = %v", out["name"])
	}
	if _, err := os.Stat(filepath.Join(dir, "chinese-skill", "reference-materials.md")); err != nil {
		t.Errorf("GBK entry not extracted: %v", err)
	}
}

func TestUploadSkillUnsupportedMethod(t *testing.T) {
	data := buildZip(t, zipFile{name: "demo/SKILL.md", body: "---\nname: demo\n---\n", method: zipMethodDeflate64})
	rec, out := uploadZip(t, t.TempDir(), "demo.zip", data)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "Deflate64") || !strings.Contains(msg, "지원하지 않는 압축 방식") {
		t.Fatalf("error = %q, want a Deflate64 message", msg)
	}
}

func TestUploadSkillEncrypted(t *testing.T) {
	data := buildZip(t, zipFile{name: "demo/SKILL.md", body: "---\nname: demo\n---\n", method: zip.Deflate})
	local := bytes.Index(data, []byte("PK\x03\x04"))
	central := bytes.Index(data, []byte("PK\x01\x02"))
	if local < 0 || central < 0 {
		t.Fatal("zip headers not found")
	}
	data[local+6] |= 1
	data[central+8] |= 1

	rec, out := uploadZip(t, t.TempDir(), "demo.zip", data)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "암호화") {
		t.Fatalf("error = %q, want an encryption hint", msg)
	}
}

func TestUploadSkillRejectsTraversal(t *testing.T) {
	data := buildZip(t,
		zipFile{name: "demo/SKILL.md", body: "---\nname: demo\n---\n", method: zip.Deflate},
		zipFile{name: "demo/../../evil.sh", body: "rm -rf /", method: zip.Deflate},
	)
	dir := t.TempDir()
	rec, out := uploadZip(t, dir, "demo.zip", data)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "illegal path") {
		t.Fatalf("error = %q, want an illegal-path error", msg)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("upload left files behind: %v", entries)
	}
}

func TestSkillNameFromFrontmatterQuoted(t *testing.T) {
	got := skillNameFromFrontmatter([]byte("---\nname: \"chinese-skill\"\ndescription: x\n---\n"))
	if got != "chinese-skill" {
		t.Fatalf("name = %q", got)
	}
}
