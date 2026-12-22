//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later
// kudeta-files is the executor file helper. The control plane validates a
// request, then runs this binary inside the agent's private mount namespace so
// SDK file I/O never happens in the control-plane address space. Paths are
// revalidated here and opened with openat2(RESOLVE_BENEATH); the tools receive
// /proc/self/fd descriptors, which removes the resolve-then-open symlink race.
//
// Protocol: one JSON request on stdin, one JSON response on stdout. With
// --serve, reads newline-delimited JSON requests and flushes one compact JSON
// response line per request until EOF or signal. Only the seven SDK file
// operations are accepted.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/workspacepath"
)

// maxRequestBytes bounds one JSON request payload (Write carries whole files).
const maxRequestBytes = 64 << 20

type request struct {
	Op        string          `json:"op"`
	Workdir   string          `json:"workdir"`
	Input     json.RawMessage `json:"input"`
	MaxOutput int             `json:"max_output"`
	OutputDir string          `json:"output_dir"`
}

type response struct {
	Content string `json:"content"`
	Error   bool   `json:"is_error"`
}

type openKind int

const (
	openRead openKind = iota
	openDirectory
	openCreate
)

type operation struct {
	key      string
	kind     openKind
	optional bool
	tool     func() actool.CoreTool
}

var operations = map[string]operation{
	"Read":      {key: "file_path", kind: openRead, tool: actool.NewRead},
	"Write":     {key: "file_path", kind: openCreate, tool: actool.NewWrite},
	"Edit":      {key: "file_path", kind: openRead, tool: actool.NewEdit},
	"MultiEdit": {key: "file_path", kind: openRead, tool: actool.NewMultiEdit},
	"LS":        {key: "path", kind: openDirectory, optional: true, tool: actool.NewLS},
	"Glob":      {key: "path", kind: openDirectory, optional: true, tool: actool.NewGlob},
	"Grep":      {key: "path", kind: openDirectory, optional: true, tool: actool.NewGrep},
}

func main() {
	_ = os.Setenv("NORMA_RIPGREP_NO_INSTALL", "1") // the helper has no host network
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	for _, arg := range os.Args[1:] {
		if arg == "--serve" {
			if err := serveStdio(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "kudeta-files:", err)
				os.Exit(1)
			}
			return
		}
	}
	resp := handleRequest(ctx, readStdin())
	if err := json.NewEncoder(os.Stdout).Encode(resp); err != nil {
		fmt.Fprintln(os.Stderr, "kudeta-files:", err)
		os.Exit(1)
	}
}

func serveStdio(ctx context.Context) error {
	return serve(ctx, os.Stdin, os.Stdout, maxRequestBytes)
}

type readLineResult struct {
	line     []byte
	tooLarge bool
	err      error
}

func serve(ctx context.Context, r io.Reader, w io.Writer, maxLine int) error {
	if maxLine <= 0 {
		maxLine = maxRequestBytes
	}
	br := bufio.NewReaderSize(r, 64<<10)
	bw := bufio.NewWriterSize(w, 64<<10)

	// Read lines on demand from a dedicated goroutine so ctx cancellation
	// (SIGTERM/SIGINT) unblocks idle stdin pipe reads immediately on Linux.
	reqCh := make(chan struct{})
	resCh := make(chan readLineResult, 1)
	go func() {
		for range reqCh {
			line, tooLarge, err := readBoundedLine(br, maxLine)
			resCh <- readLineResult{line: line, tooLarge: tooLarge, err: err}
			if err != nil {
				return
			}
		}
	}()
	defer close(reqCh)

	for {
		if ctx.Err() != nil {
			return nil
		}
		select {
		case reqCh <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		var res readLineResult
		select {
		case res = <-resCh:
		case <-ctx.Done():
			return nil
		}
		line, tooLarge, err := res.line, res.tooLarge, res.err
		if err != nil && !errors.Is(err, io.EOF) {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if len(bytes.TrimSpace(line)) == 0 && !tooLarge {
			if errors.Is(err, io.EOF) {
				return nil
			}
			continue
		}
		var resp response
		if tooLarge {
			resp = fail("file helper request exceeds %d bytes", maxLine)
		} else {
			resp = handleRequest(ctx, line)
		}
		if ctx.Err() != nil {
			return nil
		}
		if writeErr := writeResponseLine(bw, resp); writeErr != nil {
			return writeErr
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// readBoundedLine reads one newline-terminated line up to limit bytes. If a
// line exceeds limit, the excess bytes through the next newline are drained so
// subsequent NDJSON frames stay aligned.
func readBoundedLine(br *bufio.Reader, limit int) ([]byte, bool, error) {
	var buf []byte
	tooLarge := false
	for {
		frag, err := br.ReadSlice('\n')
		if !tooLarge {
			if len(buf)+len(frag) > limit {
				tooLarge = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, tooLarge, err
	}
}

func writeResponseLine(bw *bufio.Writer, resp response) error {
	encoded, err := json.Marshal(resp)
	if err != nil {
		encoded, _ = json.Marshal(fail("encode file helper response: %v", err))
	}
	if _, err := bw.Write(encoded); err != nil {
		return err
	}
	if err := bw.WriteByte('\n'); err != nil {
		return err
	}
	return bw.Flush()
}

func handleRequest(ctx context.Context, raw []byte) (resp response) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() {
		if r := recover(); r != nil {
			resp = fail("file helper panic: %v", r)
		}
	}()

	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		return fail("invalid file helper request: %v", err)
	}
	op, ok := operations[req.Op]
	if !ok {
		return fail("unsupported file operation %q", req.Op)
	}
	fields := map[string]json.RawMessage{}
	if len(req.Input) > 0 {
		if err := json.Unmarshal(req.Input, &fields); err != nil {
			return fail("invalid %s arguments: %v", req.Op, err)
		}
	}
	var target string
	if raw, ok := fields[op.key]; ok {
		_ = json.Unmarshal(raw, &target)
	}
	if target == "" {
		if !op.optional {
			return fail("%s needs %s", req.Op, op.key)
		}
		target = req.Workdir
	}

	fdPath, display, isDir, held, err := openTarget(req.Workdir, target, op.kind)
	if err != nil {
		switch req.Op {
		case "Read", "Edit", "MultiEdit":
			return fail("Error reading %s: %v", target, err)
		case "Write":
			return fail("Error writing %s: %v", target, err)
		case "LS":
			return fail("Error listing %s: %v", target, err)
		case "Grep":
			return fail("Error: %v", err)
		case "Glob":
			if errors.Is(err, os.ErrNotExist) {
				return response{Content: "No files found"}
			}
			return response{Content: "No files found"} // Glob ignores walk errors
		}
		return fail("%s %q: %v", req.Op, target, err)
	}
	defer held.Close()
	workdir := req.Workdir
	replaceFD := false
	if op.kind == openDirectory {
		if isDir {
			// Restore CWD on return so directory operations do not drift across
			// requests in --serve mode or pin a removed subdirectory.
			origDirFD, fdErr := unix.Open(".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if fdErr == nil {
				defer func() {
					_ = unix.Fchdir(origDirFD)
					_ = unix.Close(origDirFD)
				}()
			}
			// A directory descriptor through /proc/self/fd is a symlink; WalkDir
			// would not descend. Chdir makes the descriptor the process root.
			if err := os.Chdir(fdPath); err != nil {
				return fail("%s %q: %v", req.Op, target, err)
			}
			workdir = "."
			fdPath = "."
		} else {
			// Grep also accepts a single file; its tool resolves relative to the
			// descriptor's directory.
			workdir = filepath.Dir(fdPath)
			replaceFD = true
		}
	}
	fields[op.key], _ = json.Marshal(fdPath)
	input, _ := json.Marshal(fields)

	if err := ctx.Err(); err != nil {
		return fail("%s: %v", req.Op, err)
	}
	tc := &actool.ToolContext{WorkingDir: workdir, MaxOutputChars: req.MaxOutput, OutputDir: req.OutputDir}
	res, err := op.tool().Call(ctx, input, tc)
	if err != nil {
		return fail("%s: %v", req.Op, err)
	}
	content := resultText(res)
	switch req.Op {
	case "Glob":
		content = displayGlob(content, display)
	case "Read", "Write", "Edit", "MultiEdit":
		// File tools report the descriptor path; LS/Grep already print entries
		// or paths relative to the (chdir'ed) search root.
		content = strings.ReplaceAll(content, fdPath, display)
	default:
		if replaceFD {
			content = strings.ReplaceAll(content, fdPath, display)
			// A file root reaches the tool through the descriptor, so ripgrep and
			// the Go scanner print its numeric basename. Restore the real name.
			base, real := filepath.Base(fdPath), filepath.Base(display)
			lines := strings.Split(content, "\n")
			for i, line := range lines {
				switch {
				case line == base:
					lines[i] = real
				case strings.HasPrefix(line, base+":"):
					lines[i] = real + line[len(base):]
				}
			}
			content = strings.Join(lines, "\n")
		}
	}
	if content == "" && !res.IsError {
		content = "(no output)"
	}
	return response{Content: content, Error: res.IsError}
}

func readStdin() []byte {
	data, _ := io.ReadAll(io.LimitReader(os.Stdin, maxRequestBytes))
	return data
}

// openTarget validates and opens one target beneath the workspace. The returned
// descriptor path is what the SDK tool opens, so a later symlink swap cannot
// redirect it.
func openTarget(work, target string, kind openKind) (fdPath, display string, isDir bool, held *os.File, err error) {
	canonicalWork, canonicalTarget, err := workspacepath.ResolveWorkspacePath(work, target)
	if err != nil {
		return "", "", false, nil, err
	}
	rel, err := filepath.Rel(canonicalWork, canonicalTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", false, nil, fmt.Errorf("outside workspace %s", canonicalWork)
	}

	dirfd, err := unix.Open(canonicalWork, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", "", false, nil, err
	}
	defer unix.Close(dirfd)

	flags := uint64(unix.O_CLOEXEC)
	mode := uint64(0)
	switch kind {
	case openDirectory:
		flags |= unix.O_RDONLY | unix.O_DIRECTORY
	case openCreate:
		flags |= unix.O_RDONLY
		if _, statErr := os.Stat(canonicalTarget); errors.Is(statErr, os.ErrNotExist) {
			if mkErr := os.MkdirAll(filepath.Dir(canonicalTarget), 0o755); mkErr != nil {
				return "", "", false, nil, mkErr
			}
			flags |= unix.O_CREAT
			mode = 0o644
		}
	default:
		flags |= unix.O_RDONLY
	}

	fd, err := unix.Openat2(dirfd, rel, &unix.OpenHow{Flags: flags, Mode: mode, Resolve: unix.RESOLVE_BENEATH})
	if kind == openDirectory && errors.Is(err, unix.ENOTDIR) {
		flags &^= unix.O_DIRECTORY
		fd, err = unix.Openat2(dirfd, rel, &unix.OpenHow{Flags: flags, Mode: mode, Resolve: unix.RESOLVE_BENEATH})
	}
	if err != nil {
		return "", "", false, nil, err
	}
	f := os.NewFile(uintptr(fd), canonicalTarget)
	return descriptorPath(f), canonicalTarget, kind != openDirectory || flags&unix.O_DIRECTORY != 0, f, nil
}

func descriptorPath(f *os.File) string { return "/proc/self/fd/" + strconv.Itoa(int(f.Fd())) }

// displayGlob restores absolute paths after a walk rooted at ".".
func displayGlob(content, display string) string {
	if strings.TrimSpace(content) == "No files found" {
		return content
	}
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		lines[i] = filepath.Join(display, strings.TrimPrefix(line, "./"))
	}
	return strings.Join(lines, "\n")
}

func resultText(res actool.Result) string {
	var b strings.Builder
	for _, block := range res.Content {
		b.WriteString(block.Text)
	}
	return b.String()
}

func fail(format string, args ...any) response {
	return response{Content: "workspace fence: " + fmt.Sprintf(format, args...), Error: true}
}
