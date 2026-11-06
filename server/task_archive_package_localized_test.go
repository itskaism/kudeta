// SPDX-License-Identifier: AGPL-3.0-or-later
// Delete-staging conflict message for task archive packages stays Korean.

package server

import (
	"os"
	"path/filepath"
	"testing"
)

// The conflict fires when a package and its ".deleting-N" stage coexist. The
// archive worker records it in task_archives.error and the task page renders it
// directly, so it is user-visible only (no agent or planner feedback). Sibling
// errors on the same path (archiveTask, validateArchivePath) are Korean too.
//
// stageTaskArchivePackageDelete never touches the database, so a bare host can
// drive the conflict by creating both files.
func TestTaskArchiveStagedAndOriginalCoexistErrorLocalized(t *testing.T) {
	dataDir := t.TempDir()
	archivePath := taskArchivePath(dataDir, 21, "42")
	if err := os.MkdirAll(filepath.Dir(archivePath), archiveDirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archivePath, []byte("original"), archiveFileMode); err != nil {
		t.Fatal(err)
	}
	staged := archivePath + ".deleting-21"
	if err := os.WriteFile(staged, []byte("archive"), archiveFileMode); err != nil {
		t.Fatal(err)
	}
	_, moved, err := stageTaskArchivePackageDelete(archivePath, 21)
	if err == nil {
		t.Fatalf("원본과 삭제 임시 파일이 공존하면 오류가 반환되어야 합니다 (moved=%v)", moved)
	}
	if moved {
		t.Fatal("공존 모순 상태에서는 moved 가 true 가 되어서는 안 됩니다")
	}
	assertKoreanError(t, "staged_and_original_coexist", err.Error())
}
