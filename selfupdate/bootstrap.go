// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// smokeEnv short-circuits Bootstrap inside a smoke-test child.
const smokeEnv = "KUDETA_SELFUPDATE_SMOKE"

// Action tells main what to do after bootstrap.
type Action int

const (
	// Continue starts the server normally.
	Continue Action = iota
	// Restart exits with ExitRestart so the supervisor starts the new binary.
	Restart
)

// State describes this start's upgrade outcome for /api/update/check.
type State struct {
	Pending     bool
	RolledBack  bool
	FailedStage bool
	Detail      string
}

// Bootstrap runs before any port or database is opened. It either installs a
// staged binary, confirms a recent install (rolling back repeated failures) or
// does nothing.
func Bootstrap() (Action, State) {
	if os.Getenv(smokeEnv) != "" {
		return Continue, State{}
	}
	p, err := ResolvePaths()
	if err != nil {
		log.Printf("[update] 자체 점검을 건너뜁니다: %v", err)
		return Continue, State{}
	}
	if _, err := os.Stat(p.New); err == nil {
		return applyStaged(p)
	}
	if m, ok := readMarker(p.Marker); ok {
		return confirmOrRollback(p, m)
	}
	return Continue, State{}
}

// applyStaged verifies and installs the staged binary. Verification failure
// discards it and keeps the current version, which is the last defence against
// handing the supervisor a binary that cannot exec at all.
func applyStaged(p Paths) (Action, State) {
	m, _ := readMarker(p.Marker)

	if err := verifyStaged(p); err != nil {
		log.Printf("[update] 새 버전이 검증을 통과하지 못해 폐기하고 현재 버전으로 실행합니다: %v", err)
		cleanStaged(p)
		_ = os.Remove(p.Marker)
		return Continue, State{FailedStage: true, Detail: "새 버전 검증에 실패해 폐기했습니다: " + err.Error()}
	}

	if err := swap(p); err != nil {
		log.Printf("[update] 버전을 바꾸지 못해 현재 버전으로 실행합니다: %v", err)
		cleanStaged(p)
		_ = os.Remove(p.Marker)
		return Continue, State{FailedStage: true, Detail: "버전을 바꾸지 못했습니다: " + err.Error()}
	}

	// Keep the marker: the next start runs the new binary and confirms it.
	m.Attempts = 0
	if m.StagedAt == 0 {
		m.StagedAt = time.Now().Unix()
	}
	if err := writeMarker(p.Marker, m); err != nil {
		log.Printf("[update] 업그레이드 표시를 기록하지 못했습니다(자동 롤백을 사용할 수 없음): %v", err)
	}
	log.Printf("[update] 버전 %s 로 교체했습니다. 재시작을 위해 종료합니다(exit %d)", orUnknown(m.To), ExitRestart)
	return Restart, State{Pending: true}
}

// confirmOrRollback counts a start of the new version. Once the limit is
// exceeded the previous binary is restored. Counting only happens when Go code
// runs, so it covers crashes after exec; unexecutable files are caught earlier
// by the smoke test.
func confirmOrRollback(p Paths, m marker) (Action, State) {
	m.Attempts++
	if m.Attempts > maxAttempts {
		if err := rollback(p); err != nil {
			// Restarting again risks a loop, so stay on the current state and
			// let the log explain.
			log.Printf("[update] 새 버전이 %d회 연속 시작에 실패했고 롤백도 실패했습니다: %v", maxAttempts, err)
			_ = os.Remove(p.Marker)
			return Continue, State{Detail: "새 버전 시작에 실패했고 롤백도 실패했습니다: " + err.Error()}
		}
		log.Printf("[update] 새 버전이 %d회 연속 시작에 실패해 %s 로 롤백했습니다. 재시작을 위해 종료합니다(exit %d)",
			maxAttempts, orUnknown(m.From), ExitRestart)
		_ = os.Remove(p.Marker)
		return Restart, State{RolledBack: true, Detail: fmt.Sprintf("새 버전 시작에 실패해 이전 버전으로 롤백했습니다(%s)", orUnknown(m.From))}
	}
	if err := writeMarker(p.Marker, m); err != nil {
		log.Printf("[update] 업그레이드 표시를 갱신하지 못했습니다: %v", err)
	}
	log.Printf("[update] 새 버전 시작 중(%d/%d회). 안정적으로 실행되면 업그레이드를 확정합니다", m.Attempts, maxAttempts)
	return Continue, State{Pending: true}
}

// Settle confirms that the new version stayed up and clears the marker. Main
// calls it after SettleDelay.
func Settle() {
	p, err := ResolvePaths()
	if err != nil {
		return
	}
	settle(p)
}

func settle(p Paths) {
	if _, ok := readMarker(p.Marker); !ok {
		return
	}
	if err := os.Remove(p.Marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[update] 업그레이드 표시를 지우지 못했습니다: %v", err)
		return
	}
	log.Printf("[update] 새 버전이 안정적으로 실행 중입니다. 업그레이드를 마쳤습니다(이전 버전은 %s 에 보관)", p.Old)
}

// SettleDelay is how long the new version must survive before it counts as
// successful.
const SettleDelay = 30 * time.Second

// verifyStaged checks the digest side file and then really runs the binary.
func verifyStaged(p Paths) error {
	want, err := os.ReadFile(p.Sum)
	if err != nil {
		return fmt.Errorf("체크섬을 읽지 못했습니다: %w", err)
	}
	got, err := fileSHA256(p.New)
	if err != nil {
		return fmt.Errorf("체크섬을 계산하지 못했습니다: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(want)), got) {
		return errors.New("SHA256 이 일치하지 않습니다(다운로드가 손상됐거나 바뀌었습니다)")
	}
	return smokeTest(p.New)
}

// smokeTest runs the candidate with -h and requires a zero exit within 30
// seconds. This catches truncation, wrong architecture and missing libraries.
func smokeTest(bin string) error {
	if err := os.Chmod(bin, 0o755); err != nil {
		return fmt.Errorf("실행 권한을 주지 못했습니다: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "-h")
	cmd.Env = append(os.Environ(), smokeEnv+"=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return errors.New("스모크 테스트가 시간 초과했습니다(새 바이너리가 응답하지 않음)")
	}
	if err != nil {
		snippet := strings.TrimSpace(string(out))
		if len(snippet) > 300 {
			snippet = snippet[:300] + "…"
		}
		return fmt.Errorf("스모크 테스트 실패: %v: %s", err, snippet)
	}
	return nil
}

// swap installs the staged binary. Renaming a running executable is allowed on
// both Unix and Windows, so the process need not stop first.
func swap(p Paths) error {
	// Windows rename does not replace, so a backup from an earlier round has to
	// go first.
	if err := os.Remove(p.Old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("이전 백업 %s 을(를) 정리하지 못했습니다: %w", p.Old, err)
	}
	if err := os.Rename(p.Current, p.Old); err != nil {
		return fmt.Errorf("현재 버전을 백업하지 못했습니다: %w", err)
	}
	if err := os.Rename(p.New, p.Current); err != nil {
		// The current binary already moved away; put it back or the next start
		// has nothing to execute.
		if rerr := os.Rename(p.Old, p.Current); rerr != nil {
			return fmt.Errorf("새 버전 설치 실패(%v), 현재 버전 복구도 실패: %w", err, rerr)
		}
		return fmt.Errorf("새 버전 설치 실패: %w", err)
	}
	_ = os.Remove(p.Sum)
	return nil
}

// rollback restores the backup and keeps the failed binary for diagnosis.
func rollback(p Paths) error {
	if _, err := os.Stat(p.Old); err != nil {
		return fmt.Errorf("롤백할 백업이 없습니다(%s): %w", p.Old, err)
	}
	failed := p.Current + ".failed"
	_ = os.Remove(failed)
	if err := os.Rename(p.Current, failed); err != nil {
		return fmt.Errorf("실패한 버전을 옮기지 못했습니다: %w", err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		return fmt.Errorf("이전 버전을 복구하지 못했습니다: %w", err)
	}
	return nil
}

// Rollback is the manual /api/update/rollback operation. It only swaps; the
// caller exits with ExitRestart.
func Rollback() error {
	p, err := ResolvePaths()
	if err != nil {
		return err
	}
	if _, err := os.Stat(p.Old); err != nil {
		return errors.New("롤백할 이전 버전이 없습니다(" + p.Old + " 없음)")
	}
	cleanStaged(p)
	if err := smokeTest(p.Old); err != nil {
		return fmt.Errorf("이전 버전을 실행할 수 없어 롤백을 거부합니다: %w", err)
	}
	// Swap current and backup so the rollback itself stays reversible.
	tmp := p.Current + ".swap"
	_ = os.Remove(tmp)
	if err := os.Rename(p.Current, tmp); err != nil {
		return fmt.Errorf("현재 버전을 옮기지 못했습니다: %w", err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		_ = os.Rename(tmp, p.Current)
		return fmt.Errorf("이전 버전을 설치하지 못했습니다: %w", err)
	}
	if err := os.Rename(tmp, p.Old); err != nil {
		log.Printf("[update] 롤백 후 백업을 정리하지 못했습니다(실행에는 영향 없음): %v", err)
	}
	_ = os.Remove(p.Marker)
	return nil
}

// HasBackup reports whether a previous version is available for rollback.
func HasBackup() bool {
	p, err := ResolvePaths()
	if err != nil {
		return false
	}
	_, err = os.Stat(p.Old)
	return err == nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
