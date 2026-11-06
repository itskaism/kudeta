// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

// indexBytes is the index's real footprint, including the WAL and shared-memory
// file an operator sees next to it.
func (t *Traffic) indexBytes() int64 {
	base := filepath.Join(t.dir, "_index", "index.sqlite")
	var total int64
	for _, path := range []string{base, base + "-wal", base + "-shm"} {
		if st, err := os.Stat(path); err == nil {
			total += st.Size()
		}
	}
	return total
}

// reclaim returns space freed by deletions to the filesystem.
//
// Deleting only makes pages invisible: SQLite chains them onto the freelist and
// the contentless full-text index writes tombstones instead of dropping
// postings. The work is proportional to what was deleted, so it runs in the
// background in bounded steps that release wmu between them; holding the lock
// would stall record(), which the proxy calls before answering the client.
// Best-effort: failure costs disk space only, and the next deletion resumes.
func (t *Traffic) reclaim() {
	if !t.reclaiming.CompareAndSwap(false, true) {
		return // one pass at a time
	}
	t.reaping.Go(func() {
		defer t.reclaiming.Store(false)
		// One pinned connection: hundreds of statements would otherwise churn the
		// pool and split freelist readings from the vacuum they measure.
		ctx := context.Background()
		conn, err := t.db.Conn(ctx)
		if err != nil {
			log.Printf("[traffic] failed to reclaim index space (getting a connection): %v", err)
			return
		}
		defer conn.Close()

		deadline := time.Now().Add(reclaimBudget)
		merges := reclaimMergeSteps
		for step := 0; ; step++ {
			t.wmu.Lock()
			progressed, err := t.reclaimChunk(ctx, conn, &merges)
			t.wmu.Unlock()
			if err != nil {
				log.Printf("[traffic] failed to reclaim index space: %v", err)
				return
			}
			if !progressed {
				break
			}
			if t.stopping() {
				return
			}
			if step+1 >= reclaimMaxSteps {
				log.Printf("[traffic] index space reclamation unfinished (used up the %d-step limit); will continue on the next deletion", reclaimMaxSteps)
				return
			}
			if time.Now().After(deadline) {
				log.Printf("[traffic] index space reclamation unfinished (used up the %s budget); will continue on the next deletion", reclaimBudget)
				return
			}
		}
		// A TRUNCATE checkpoint is what makes the result visible: PASSIVE would
		// leave the WAL at its high-water mark.
		t.wmu.Lock()
		defer t.wmu.Unlock()
		if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			log.Printf("[traffic] failed to truncate WAL: %v", err)
		}
	})
}

// reclaimChunk performs one bounded step and reports progress. Callers hold wmu.
func (t *Traffic) reclaimChunk(ctx context.Context, conn *sql.Conn, merges *int) (bool, error) {
	progressed := false
	if t.fts && *merges > 0 {
		// A negative rank is fts5's page budget for one incremental merge.
		if _, err := conn.ExecContext(ctx, `INSERT INTO ex_fts(ex_fts, rank) VALUES('merge', ?)`, -reclaimMergePages); err != nil {
			return false, fmt.Errorf("merge full-text index: %w", err)
		}
		*merges--
		progressed = true
	}
	if !t.incrementalVacuum {
		// incremental_vacuum is a silent no-op without auto_vacuum; the merge above
		// still pays off.
		return progressed, nil
	}
	var before, after int
	if err := conn.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&before); err != nil {
		return false, err
	}
	if before == 0 {
		return progressed, nil
	}
	// The budget is a constant; pragma arguments cannot be bound.
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, reclaimChunkPages)); err != nil {
		return false, fmt.Errorf("reclaim free index pages: %w", err)
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&after); err != nil {
		return false, err
	}
	// Progress, not an empty freelist: some pages cannot be moved to the end of
	// the file, so a residual freelist is normal.
	return progressed || after < before, nil
}
