// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestFilesHelperRequiresValidSuccessAndZeroExit(t *testing.T) {
	shell := executorShell(t)
	dir := t.TempDir()
	helper := filepath.Join(t.TempDir(), "fixture-helper")
	t.Setenv("KUDETA_EXECUTOR_SHELL", shell)
	t.Setenv("KUDETA_FILES_HELPER", helper)
	for _, test := range []struct {
		name, payload string
		exit          int
		wantError     bool
	}{
		{"healthy-control", `{"content":"healthy child control","is_error":false}`, 0, false},
		{"failed-process-with-healthy-json", `{"content":"healthy child control","is_error":false}`, 42, true},
		{"missing-verdict-metadata", `{}`, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := fmt.Sprintf("#!/bin/sh\nprintf '%%s' '%s'\nexit %d\n", test.payload, test.exit)
			if err := os.WriteFile(helper, []byte(program), 0o700); err != nil {
				t.Fatal(err)
			}
			in, _ := json.Marshal(map[string]string{"file_path": "control.txt"})
			result, err := callFilesHelper(context.Background(), "Read", in, &actool.ToolContext{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != test.wantError {
				t.Fatalf("child exit=%d reported is_error=%v", test.exit, result.IsError)
			}
		})
	}
}
