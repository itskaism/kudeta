// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// LLMProfile is one stored model endpoint. The secret never leaves through JSON.
type LLMProfile struct {
	ID            int64   `json:"id"`
	Name          string  `json:"name"`
	Format        string  `json:"format"`
	BaseURL       string  `json:"base_url,omitempty"`
	Proxy         string  `json:"proxy,omitempty"`
	Model         string  `json:"model"`
	APIKey        string  `json:"-"`
	APIKeyHint    string  `json:"api_key_hint,omitempty"`
	RatePerSecond float64 `json:"rate_per_second"`
	RatePerMinute float64 `json:"rate_per_minute"`
	// MaxConcurrency caps simultaneous in-flight LLM requests for this profile;
	// 0 leaves in-flight concurrency unlimited.
	MaxConcurrency int `json:"max_concurrency"`
	// ContextWindowK sizes local compaction; 0 means the 200K default.
	ContextWindowK int `json:"context_window_k"`
	// ThinkingType is the thinking switch: "", "disabled" or "enabled".
	ThinkingType string `json:"thinking_type"`
	// ReasoningEffort is the independent thinking intensity.
	ReasoningEffort string `json:"reasoning_effort"`
	IsDefault       bool   `json:"is_default"`
	// Priority orders the failover chain; the active profile still heads it.
	Priority int `json:"priority"`
	// PoolExclude keeps the profile out of the failover chain while explicit
	// bindings can still use it.
	PoolExclude bool `json:"pool_exclude"`
	// Streaming selects SSE; false uses a single response.
	Streaming bool `json:"streaming"`
	// MaxTokens caps one reply; 0 sends no cap.
	MaxTokens int `json:"max_tokens"`
	// MaxTokensField picks the request key for the cap; "" means max_tokens.
	MaxTokensField string `json:"max_tokens_field"`
	// SessionHeaderKey names an optional session-id request header.
	SessionHeaderKey string `json:"session_header_key"`
	// Prices are EUR per 1M tokens; 0 means unset.
	PriceInputPerM      float64 `json:"price_input_per_m,omitempty"`
	PriceOutputPerM     float64 `json:"price_output_per_m,omitempty"`
	PriceCacheReadPerM  float64 `json:"price_cache_read_per_m,omitempty"`
	PriceCacheWritePerM float64 `json:"price_cache_write_per_m,omitempty"`
	// Retry overrides the per-endpoint layers; its zero value inherits.
	Retry RetryOverride `json:"retry"`
	// Non-secret OAuth metadata populated via LEFT JOIN llm_oauth_accounts.
	OAuthProvider    string     `json:"oauth_provider,omitempty"`
	OAuthAuthMode    string     `json:"oauth_auth_mode,omitempty"`
	OAuthEmail       string     `json:"oauth_email,omitempty"`
	OAuthAccountID   string     `json:"oauth_account_id,omitempty"`
	OAuthExpiresAt   *time.Time `json:"oauth_expires_at,omitempty"`
	OAuthRefreshable bool       `json:"oauth_refreshable,omitempty"`
}

// profileRetryCols is the per-layer retry block; RetryOverride itself lives in
// llmretry.go.
const profileRetryCols = `COALESCE(p.retry_connect_attempts,0),COALESCE(p.retry_connect_interval_ms,0),` +
	`COALESCE(p.retry_empty_attempts,0),COALESCE(p.retry_empty_interval_ms,0),` +
	`COALESCE(p.retry_stream_attempts,0),COALESCE(p.retry_stream_interval_ms,0)`

const profilePriceCols = `COALESCE(p.price_input_per_m,0),COALESCE(p.price_output_per_m,0),` +
	`COALESCE(p.price_cache_read_per_m,0),COALESCE(p.price_cache_write_per_m,0)`

const profileOAuthCols = `COALESCE(oa.provider_id,''),COALESCE(oa.auth_mode,''),COALESCE(oa.email,''),` +
	`COALESCE(oa.account_id,''),oa.expires_at,(COALESCE(oa.refresh_token,'') <> '')`

const profileFromJoin = `llm_profiles p LEFT JOIN llm_oauth_accounts oa ON oa.profile_id = p.id`

// profileSelect builds a read projection. The seventh column is the masked
// hint, or the secret for keyed loads; the remaining order is identical.
func profileSelect(withKey bool) string {
	keyCol := `COALESCE(p.api_key_hint,'')`
	if withKey {
		keyCol = `COALESCE(p.api_key,'')`
	}
	return `p.id,p.name,p.format,COALESCE(p.base_url,''),COALESCE(p.proxy,''),p.model,` + keyCol +
		`,p.rate_per_second,p.rate_per_minute,COALESCE(p.max_concurrency,0),p.context_window_k,COALESCE(p.reasoning_effort,''),` +
		`p.is_default,p.priority,p.pool_exclude,COALESCE(p.thinking_type,''),COALESCE(p.streaming,true),` +
		`COALESCE(p.max_tokens,0),COALESCE(p.max_tokens_field,''),COALESCE(p.session_header_key,''),` +
		profileRetryCols + `,` + profilePriceCols + `,` + profileOAuthCols
}

var (
	profileCols    = profileSelect(false)
	profileColsKey = profileSelect(true)
)

// scanProfile reads one row in projection order; keyTarget receives the seventh
// column (hint or secret depending on the projection used). A keyed projection
// transparently decrypts that column, failing closed on damaged ciphertext.
func scanProfile(sc interface{ Scan(...any) error }, withKey bool, keyTarget *string, p *LLMProfile) error {
	var oauthExpires sql.NullTime
	if err := sc.Scan(&p.ID, &p.Name, &p.Format, &p.BaseURL, &p.Proxy, &p.Model, keyTarget,
		&p.RatePerSecond, &p.RatePerMinute, &p.MaxConcurrency, &p.ContextWindowK, &p.ReasoningEffort, &p.IsDefault,
		&p.Priority, &p.PoolExclude, &p.ThinkingType, &p.Streaming, &p.MaxTokens,
		&p.MaxTokensField, &p.SessionHeaderKey,
		&p.Retry.Connect.Attempts, &p.Retry.Connect.IntervalMS,
		&p.Retry.Empty.Attempts, &p.Retry.Empty.IntervalMS,
		&p.Retry.Stream.Attempts, &p.Retry.Stream.IntervalMS,
		&p.PriceInputPerM, &p.PriceOutputPerM, &p.PriceCacheReadPerM, &p.PriceCacheWritePerM,
		&p.OAuthProvider, &p.OAuthAuthMode, &p.OAuthEmail, &p.OAuthAccountID, &oauthExpires, &p.OAuthRefreshable); err != nil {
		return err
	}
	if oauthExpires.Valid {
		t := oauthExpires.Time.UTC()
		p.OAuthExpiresAt = &t
	}
	if !withKey {
		return nil
	}
	plain, err := decryptSecretAAD(*keyTarget, llmProfileAPIKeyAAD(p.ID))
	if err != nil {
		return fmt.Errorf("profile %d api key: %w", p.ID, err)
	}
	*keyTarget = plain
	return nil
}

func llmProfileAPIKeyAAD(profileID int64) string {
	return fmt.Sprintf("llm_profiles:api_key:%d", profileID)
}

func (d *DB) ListProfiles() ([]*LLMProfile, error) {
	rows, err := d.Query(`SELECT ` + profileCols + ` FROM ` + profileFromJoin + ` ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*LLMProfile
	for rows.Next() {
		var p LLMProfile
		if err := scanProfile(rows, false, &p.APIKeyHint, &p); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// ActiveProfile returns the active profile with its secret, or nil.
func (d *DB) ActiveProfile() (*LLMProfile, error) {
	var p LLMProfile
	err := scanProfile(d.QueryRow(`SELECT `+profileColsKey+` FROM `+profileFromJoin+` WHERE p.is_default LIMIT 1`), true, &p.APIKey, &p)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &p, err
}

// ProfileByID returns one profile with its secret, or nil when absent.
func (d *DB) ProfileByID(id int64) (*LLMProfile, error) {
	var p LLMProfile
	err := scanProfile(d.QueryRow(`SELECT `+profileColsKey+` FROM `+profileFromJoin+` WHERE p.id=$1`, id), true, &p.APIKey, &p)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &p, err
}

// PoolProfiles returns the failover chain in walk order: active first, then
// eligible others by descending priority and ascending id. A profile is eligible
// with a static secret, an attached OAuth account, or as a keyless Ollama
// endpoint; excluded rows stay out.
func (d *DB) PoolProfiles() ([]*LLMProfile, error) {
	rows, err := d.Query(`SELECT ` + profileColsKey + ` FROM ` + profileFromJoin + `
WHERE (COALESCE(p.api_key,'') <> '' OR p.format='ollama' OR COALESCE(oa.access_token,'') <> '')
  AND (p.is_default OR NOT p.pool_exclude)
ORDER BY p.is_default DESC, p.priority DESC, p.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*LLMProfile
	for rows.Next() {
		var p LLMProfile
		if err := scanProfile(rows, true, &p.APIKey, &p); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// SaveProfile inserts (ID==0) or updates a row. A blank secret on update keeps
// the stored one.
func (d *DB) SaveProfile(p *LLMProfile) (int64, error) {
	p.APIKey = strings.TrimSpace(p.APIKey)
	plainKey := p.APIKey
	if strings.HasPrefix(plainKey, secretPrefix) || strings.HasPrefix(plainKey, secretPrefixV2) {
		decrypted, err := decryptSecretAAD(plainKey, llmProfileAPIKeyAAD(p.ID))
		if err != nil {
			return 0, fmt.Errorf("profile %d api key: %w", p.ID, err)
		}
		plainKey = decrypted
	}
	hint := p.APIKeyHint
	if len(plainKey) >= 4 {
		hint = "…" + plainKey[len(plainKey)-4:]
	}
	if p.MaxConcurrency < 0 {
		p.MaxConcurrency = 0
	}
	retry := p.Retry.Clamped()
	if p.ID == 0 {
		// Wrap INSERT + row-bound AAD re-seal + pricing in one transaction so a
		// crash or failure between statements can never leave an undecryptable key.
		tx, err := d.Begin()
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()

		var id int64
		err = tx.QueryRow(`INSERT INTO llm_profiles(name,format,base_url,proxy,model,api_key,api_key_hint,rate_per_second,rate_per_minute,max_concurrency,context_window_k,reasoning_effort,priority,pool_exclude,thinking_type,streaming,max_tokens,max_tokens_field,session_header_key,retry_connect_attempts,retry_connect_interval_ms,retry_empty_attempts,retry_empty_interval_ms,retry_stream_attempts,retry_stream_interval_ms)
VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),$5,NULL,NULLIF($6,''),$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24) RETURNING id`,
			p.Name, p.Format, p.BaseURL, p.Proxy, p.Model, hint,
			p.RatePerSecond, p.RatePerMinute, p.MaxConcurrency, p.ContextWindowK, p.ReasoningEffort,
			p.Priority, p.PoolExclude, p.ThinkingType, p.Streaming, p.MaxTokens,
			p.MaxTokensField, p.SessionHeaderKey,
			retry.Connect.Attempts, retry.Connect.IntervalMS,
			retry.Empty.Attempts, retry.Empty.IntervalMS,
			retry.Stream.Attempts, retry.Stream.IntervalMS).Scan(&id)
		if err != nil {
			return 0, err
		}
		if plainKey != "" {
			rowBound, rerr := encryptSecretAAD(plainKey, llmProfileAPIKeyAAD(id))
			if rerr != nil {
				return 0, fmt.Errorf("encrypt row-bound profile api key: %w", rerr)
			}
			if _, err = tx.Exec(`UPDATE llm_profiles SET api_key=$1 WHERE id=$2`, rowBound, id); err != nil {
				return 0, err
			}
		}
		if _, err = tx.Exec(`UPDATE llm_profiles SET price_input_per_m=($1),price_output_per_m=($2),price_cache_read_per_m=($3),price_cache_write_per_m=($4) WHERE id=$5`,
			p.PriceInputPerM, p.PriceOutputPerM, p.PriceCacheReadPerM, p.PriceCacheWritePerM, id); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return id, nil
	}
	if p.APIKey == "" {
		_, err := d.Exec(`UPDATE llm_profiles SET name=$1,format=$2,base_url=NULLIF($3,''),proxy=NULLIF($4,''),model=$5,rate_per_second=$6,rate_per_minute=$7,max_concurrency=$8,context_window_k=$9,reasoning_effort=$10,priority=$11,pool_exclude=$12,thinking_type=$13,streaming=$14,max_tokens=$15,max_tokens_field=$16,session_header_key=$17,retry_connect_attempts=$18,retry_connect_interval_ms=$19,retry_empty_attempts=$20,retry_empty_interval_ms=$21,retry_stream_attempts=$22,retry_stream_interval_ms=$23 WHERE id=$24`,
			p.Name, p.Format, p.BaseURL, p.Proxy, p.Model, p.RatePerSecond, p.RatePerMinute,
			p.MaxConcurrency, p.ContextWindowK, p.ReasoningEffort, p.Priority, p.PoolExclude, p.ThinkingType,
			p.Streaming, p.MaxTokens, p.MaxTokensField, p.SessionHeaderKey,
			retry.Connect.Attempts, retry.Connect.IntervalMS,
			retry.Empty.Attempts, retry.Empty.IntervalMS,
			retry.Stream.Attempts, retry.Stream.IntervalMS, p.ID)
		if err == nil {
			_, err = d.saveProfilePrices(p.ID, p)
		}
		return p.ID, err
	}
	storedKey, err := encryptSecretAAD(plainKey, llmProfileAPIKeyAAD(p.ID))
	if err != nil {
		return 0, fmt.Errorf("encrypt profile api key: %w", err)
	}
	_, err = d.Exec(`UPDATE llm_profiles SET name=$1,format=$2,base_url=NULLIF($3,''),proxy=NULLIF($4,''),model=$5,api_key=$6,api_key_hint=$7,rate_per_second=$8,rate_per_minute=$9,max_concurrency=$10,context_window_k=$11,reasoning_effort=$12,priority=$13,pool_exclude=$14,thinking_type=$15,streaming=$16,max_tokens=$17,max_tokens_field=$18,session_header_key=$19,retry_connect_attempts=$20,retry_connect_interval_ms=$21,retry_empty_attempts=$22,retry_empty_interval_ms=$23,retry_stream_attempts=$24,retry_stream_interval_ms=$25 WHERE id=$26`,
		p.Name, p.Format, p.BaseURL, p.Proxy, p.Model, storedKey, hint,
		p.RatePerSecond, p.RatePerMinute, p.MaxConcurrency, p.ContextWindowK, p.ReasoningEffort,
		p.Priority, p.PoolExclude, p.ThinkingType, p.Streaming, p.MaxTokens,
		p.MaxTokensField, p.SessionHeaderKey,
		retry.Connect.Attempts, retry.Connect.IntervalMS,
		retry.Empty.Attempts, retry.Empty.IntervalMS,
		retry.Stream.Attempts, retry.Stream.IntervalMS, p.ID)
	if err == nil {
		_, err = d.saveProfilePrices(p.ID, p)
	}
	return p.ID, err
}

// saveProfilePrices is a separate small write so the pricing surface does not
// widen the three main statements.
func (d *DB) saveProfilePrices(id int64, p *LLMProfile) (sql.Result, error) {
	return d.Exec(`UPDATE llm_profiles SET price_input_per_m=($1),price_output_per_m=($2),price_cache_read_per_m=($3),price_cache_write_per_m=($4) WHERE id=$5`,
		p.PriceInputPerM, p.PriceOutputPerM, p.PriceCacheReadPerM, p.PriceCacheWritePerM, id)
}

var (
	ErrActiveLLMProfileDelete      = errors.New("cannot delete the active LLM profile; activate another profile first")
	ErrLLMProfileReferencesChanged = errors.New("LLM profile references changed while deleting; retry the request")
	ErrLLMProfileNotFound          = errors.New("LLM profile not found")
)

func (d *DB) DeleteProfile(id int64) error {
	return d.DeleteProfileContext(context.Background(), id)
}

// DeleteProfileContext deletes a non-active profile while preserving task
// failover cursors. Reference races are retried, bounded by attempts and time.
func (d *DB) DeleteProfileContext(ctx context.Context, id int64) error {
	const attempts = 8
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for range attempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		retry, err := d.deleteProfile(ctx, id)
		if err != nil || !retry {
			return err
		}
	}
	return fmt.Errorf("%w: profile %d", ErrLLMProfileReferencesChanged, id)
}

// deleteProfile makes one deletion attempt. It reports retry when a reference
// appeared after the child lock set was taken.
func (d *DB) deleteProfile(ctx context.Context, id int64) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// Child rows first: reference setters take the same order. Sorting also
	// stabilizes concurrent deletions with overlapping chains.
	lockedTasks, err := lockProfileReferenceRows(ctx, tx, `SELECT t.id
FROM tasks t
WHERE t.llm_profile_id=$1
   OR t.active_llm_profile_id=$1
   OR EXISTS (
       SELECT 1 FROM task_llm_profiles x
       WHERE x.task_id=t.id AND x.profile_id=$1
   )
ORDER BY t.id
FOR UPDATE OF t`, id)
	if err != nil {
		return false, err
	}
	lockedAgents, err := lockProfileReferenceRows(ctx, tx, `SELECT id FROM agents
WHERE llm_profile_id=$1
ORDER BY id
FOR UPDATE`, id)
	if err != nil {
		return false, err
	}
	lockedConvs, err := lockProfileReferenceRows(ctx, tx, `SELECT id FROM conversations
WHERE llm_profile_id=$1
ORDER BY id
FOR UPDATE`, id)
	if err != nil {
		return false, err
	}

	var isDefault bool
	err = tx.QueryRowContext(ctx, `SELECT is_default FROM llm_profiles WHERE id=$1 FOR UPDATE`, id).Scan(&isDefault)
	if err == sql.ErrNoRows {
		return false, ErrLLMProfileNotFound
	}
	if err != nil {
		return false, err
	}
	if isDefault {
		return false, ErrActiveLLMProfileDelete
	}

	// A child may have committed a new reference between step one and the profile
	// lock. Only children already covered by this attempt's lock set are safe;
	// acquiring another child lock now would invert the order.
	rows, err := tx.QueryContext(ctx, `SELECT ref_kind, ref_id FROM (
	SELECT 'task'::text AS ref_kind, t.id AS ref_id
FROM tasks t
WHERE t.llm_profile_id=$1
   OR t.active_llm_profile_id=$1
   OR EXISTS (
       SELECT 1 FROM task_llm_profiles x
       WHERE x.task_id=t.id AND x.profile_id=$1
   )
	UNION ALL
	SELECT 'agent', a.id FROM agents a WHERE a.llm_profile_id=$1
	UNION ALL
	SELECT 'conversation', c.id FROM conversations c WHERE c.llm_profile_id=$1
) refs
ORDER BY ref_kind, ref_id`, id)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var kind string
		var refID int64
		if err := rows.Scan(&kind, &refID); err != nil {
			rows.Close()
			return false, err
		}
		switch kind {
		case "task":
			if _, ok := lockedTasks[refID]; !ok {
				rows.Close()
				return true, nil
			}
		case "agent":
			if _, ok := lockedAgents[refID]; !ok {
				rows.Close()
				return true, nil
			}
		case "conversation":
			if _, ok := lockedConvs[refID]; !ok {
				rows.Close()
				return true, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}

	type affected struct {
		taskID   int64
		position int
		active   bool
	}
	rows, err = tx.QueryContext(ctx, `SELECT x.task_id, x.position, COALESCE(t.active_llm_profile_id=$1, false)
FROM task_llm_profiles x
JOIN tasks t ON t.id=x.task_id
WHERE x.profile_id=$1
ORDER BY x.task_id`, id)
	if err != nil {
		return false, err
	}
	var tasks []affected
	for rows.Next() {
		var a affected
		if err := rows.Scan(&a.taskID, &a.position, &a.active); err != nil {
			rows.Close()
			return false, err
		}
		tasks = append(tasks, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM llm_profiles WHERE id=$1`, id); err != nil {
		return false, err
	}
	for _, a := range tasks {
		if !a.active {
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET llm_chain_revision=llm_chain_revision+1 WHERE id=$1`, a.taskID); err != nil {
				return false, err
			}
			continue
		}
		// Only a later ready member may succeed the cursor; profiles before a
		// manually selected one must not revive.
		var next int64
		err := tx.QueryRowContext(ctx, `SELECT profile_id FROM task_llm_profiles
WHERE task_id=$1 AND position>$2 AND status='ready'
ORDER BY position
LIMIT 1`, a.taskID, a.position).Scan(&next)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `DELETE FROM task_llm_profiles WHERE task_id=$1`, a.taskID); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks
SET active_llm_profile_id=NULL, llm_profile_id=NULL, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, a.taskID); err != nil {
				return false, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks
SET active_llm_profile_id=$2, llm_profile_id=$2, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, a.taskID, next); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return false, nil
}

func lockProfileReferenceRows(ctx context.Context, tx *sql.Tx, query string, profileID int64) (map[int64]struct{}, error) {
	rows, err := tx.QueryContext(ctx, query, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	locked := make(map[int64]struct{})
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		locked[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return locked, nil
}

// SetActiveProfile makes id the single default row.
func (d *DB) SetActiveProfile(id int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE llm_profiles SET is_default=false WHERE is_default`); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE llm_profiles SET is_default=true WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrLLMProfileNotFound
	}
	return tx.Commit()
}

// ---------- Agents and prompts ----------

type Agent struct {
	ID                        int64  `json:"id"`
	Key                       string `json:"key"`
	Name                      string `json:"name"`
	Description               string `json:"description"`
	Role                      string `json:"role"`
	Builtin                   bool   `json:"builtin"`
	Enabled                   bool   `json:"enabled"`
	LLMProfileID              *int64 `json:"llm_profile_id"`
	MaxTurns                  int    `json:"max_turns"`
	RunSecs                   int    `json:"run_seconds"`
	WebSearch                 bool   `json:"web_search"`
	InteractiveShell          bool   `json:"interactive_shell"`
	WrapupPrompt              string `json:"wrapup_prompt"`
	WrapupMaxTurns            int    `json:"wrapup_max_turns"`
	TaskTimeoutWrapupPrompt   string `json:"task_timeout_wrapup_prompt"`
	TaskTimeoutWrapupMaxTurns int    `json:"task_timeout_wrapup_max_turns"`
	TriggerRunMode            string `json:"trigger_run_mode"`
	TriggerMergeMode          string `json:"trigger_merge_mode"`
	TriggerMaxParallel        int    `json:"trigger_max_parallel"`
}

const agentCols = `id,key,name,COALESCE(description,''),role,builtin,enabled,COALESCE(max_turns,0),COALESCE(run_seconds,600),COALESCE(web_search,false),COALESCE(interactive_shell,false),COALESCE(wrapup_prompt,''),COALESCE(wrapup_max_turns,0),COALESCE(task_timeout_wrapup_prompt,''),COALESCE(task_timeout_wrapup_max_turns,0),COALESCE(trigger_run_mode,'serial'),COALESCE(trigger_merge_mode,'all'),COALESCE(trigger_max_parallel,5),llm_profile_id`

func scanAgent(sc interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var profile sql.NullInt64
	err := sc.Scan(&a.ID, &a.Key, &a.Name, &a.Description, &a.Role, &a.Builtin, &a.Enabled,
		&a.MaxTurns, &a.RunSecs, &a.WebSearch, &a.InteractiveShell, &a.WrapupPrompt,
		&a.WrapupMaxTurns, &a.TaskTimeoutWrapupPrompt, &a.TaskTimeoutWrapupMaxTurns,
		&a.TriggerRunMode, &a.TriggerMergeMode, &a.TriggerMaxParallel, &profile)
	if err == nil && profile.Valid {
		id := profile.Int64
		a.LLMProfileID = &id
	}
	return &a, err
}

func (d *DB) ListAgents() ([]*Agent, error) {
	rows, err := d.Query(`SELECT ` + agentCols + ` FROM agents ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *DB) GetAgentByKey(key string) (*Agent, error) {
	a, err := scanAgent(d.QueryRow(`SELECT `+agentCols+` FROM agents WHERE key=$1`, key))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// AgentBindingCounts returns MCP, skill and tool binding counts per agent in
// grouped queries; absent keys mean zero.
func (d *DB) AgentBindingCounts() (mcp, skill map[int64]int, tools map[string]int, err error) {
	mcp, skill, tools = map[int64]int{}, map[int64]int{}, map[string]int{}
	byID := func(q string, into map[int64]int) error {
		rows, err := d.Query(q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				return err
			}
			into[id] = n
		}
		return rows.Err()
	}
	if err = byID(`SELECT agent_id, count(DISTINCT resource_id) FROM agent_visibility WHERE resource_kind='mcp' AND enabled GROUP BY agent_id`, mcp); err != nil {
		return
	}
	if err = byID(`SELECT agent_id, count(*) FROM agent_skill_visibility WHERE enabled GROUP BY agent_id`, skill); err != nil {
		return
	}
	rows, err := d.Query(`SELECT elem, count(*) FROM tools, jsonb_array_elements_text(agents) AS elem GROUP BY elem`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			return mcp, skill, tools, err
		}
		tools[key] = n
	}
	err = rows.Err()
	return
}

func (d *DB) CreateAgent(key, name, description string) (*Agent, error) {
	return scanAgent(d.QueryRow(`
INSERT INTO agents(key, name, description, role, builtin, enabled)
VALUES ($1, $2, NULLIF($3,''), 'assistant', false, true)
RETURNING `+agentCols, key, name, description))
}

func (d *DB) UpdateAgentMeta(key, name, description string) error {
	_, err := d.Exec(`UPDATE agents SET name=$2, description=NULLIF($3,'') WHERE key=$1 AND builtin=false`, key, name, description)
	return err
}

func (d *DB) DeleteAgent(key string) error {
	_, err := d.Exec(`DELETE FROM agents WHERE key=$1 AND builtin=false`, key)
	return err
}

func (d *DB) SetAgentMaxTurns(key string, maxTurns int) error {
	if maxTurns < 0 {
		maxTurns = 0
	}
	_, err := d.Exec(`UPDATE agents SET max_turns=$1 WHERE key=$2`, maxTurns, key)
	return err
}

// SetAgentLLMProfile binds (non-nil) or clears (nil) an agent's profile.
func (d *DB) SetAgentLLMProfile(key string, id *int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var agentID int64
	err = tx.QueryRow(`SELECT id FROM agents WHERE key=$1 FOR UPDATE`, key).Scan(&agentID)
	if err == sql.ErrNoRows {
		return tx.Commit() // unknown key keeps the historical no-op
	}
	if err != nil {
		return err
	}
	if err := lockLLMProfileForReference(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE agents SET llm_profile_id=$1 WHERE id=$2`, id, agentID); err != nil {
		return err
	}
	return tx.Commit()
}

// lockLLMProfileForReference takes the profile side of the shared child-first
// lock order. The caller already owns the referencing child row.
func lockLLMProfileForReference(tx *sql.Tx, profileID *int64) error {
	if profileID == nil {
		return nil
	}
	var id int64
	err := tx.QueryRow(`SELECT id FROM llm_profiles WHERE id=$1 FOR KEY SHARE`, *profileID).Scan(&id)
	if err == sql.ErrNoRows {
		return ErrLLMProfileNotFound
	}
	return err
}

func (d *DB) SetAgentWebSearch(key string, on bool) error {
	_, err := d.Exec(`UPDATE agents SET web_search=$1 WHERE key=$2`, on, key)
	return err
}

func (d *DB) SetAgentInteractiveShell(key string, on bool) error {
	_, err := d.Exec(`UPDATE agents SET interactive_shell=$1 WHERE key=$2`, on, key)
	return err
}

func (d *DB) SetAgentWrapupPrompt(key, prompt string) error {
	_, err := d.Exec(`UPDATE agents SET wrapup_prompt=$1 WHERE key=$2`, prompt, key)
	return err
}

func (d *DB) SetAgentWrapupMaxTurns(key string, n int) error {
	_, err := d.Exec(`UPDATE agents SET wrapup_max_turns=$1 WHERE key=$2`, n, key)
	return err
}

func (d *DB) SetAgentTaskTimeoutWrapup(key, prompt string, maxTurns int) error {
	_, err := d.Exec(`UPDATE agents SET task_timeout_wrapup_prompt=$1, task_timeout_wrapup_max_turns=$2 WHERE key=$3`, prompt, maxTurns, key)
	return err
}

func (d *DB) SetAgentRunSeconds(key string, runSecs int) error {
	if runSecs < 0 {
		runSecs = 0
	}
	_, err := d.Exec(`UPDATE agents SET run_seconds=$1 WHERE key=$2`, runSecs, key)
	return err
}

// SetAgentTriggerBehavior whitelists the trigger enums so dirty input cannot
// stall the scheduler.
func (d *DB) SetAgentTriggerBehavior(key, runMode, mergeMode string, maxParallel int) error {
	switch runMode {
	case "serial", "parallel":
	default:
		runMode = "serial"
	}
	switch mergeMode {
	case "by_task", "all", "none":
	default:
		mergeMode = "by_task"
	}
	if maxParallel < 0 {
		maxParallel = 0
	}
	_, err := d.Exec(`UPDATE agents SET trigger_run_mode=$1, trigger_merge_mode=$2, trigger_max_parallel=$3 WHERE key=$4`,
		runMode, mergeMode, maxParallel, key)
	return err
}

type PromptVar struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Example     string `json:"example"`
	Source      string `json:"source"`
}

func (d *DB) PromptVars(agentID int64) ([]PromptVar, error) {
	rows, err := d.Query(`SELECT var_name,COALESCE(description,''),COALESCE(example,''),source FROM agent_prompt_vars WHERE agent_id=$1 ORDER BY var_name`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptVar{}
	for rows.Next() {
		var v PromptVar
		if err := rows.Scan(&v.Name, &v.Description, &v.Example, &v.Source); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (d *DB) CurrentPrompt(agentID int64) (string, error) {
	var tmpl sql.NullString
	err := d.QueryRow(`SELECT p.template_text FROM agents a JOIN agent_prompts p ON p.id=a.current_prompt_id WHERE a.id=$1`, agentID).Scan(&tmpl)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return tmpl.String, err
}

// SeedPromptIfEmpty installs the built-in template only while no version
// exists, so a user edit always wins.
func (d *DB) SeedPromptIfEmpty(agentID int64, tmpl string) error {
	var current sql.NullInt64
	if err := d.QueryRow(`SELECT current_prompt_id FROM agents WHERE id=$1`, agentID).Scan(&current); err != nil {
		return err
	}
	if current.Valid {
		return nil
	}
	_, err := d.SavePrompt(agentID, tmpl, "built-in default", "system")
	return err
}

func (d *DB) ResetPromptToDefault(agentID int64, tmpl string) (int, error) {
	return d.SavePrompt(agentID, tmpl, "restore to built-in default", "system")
}

// SavePrompt appends a version and points the agent at it.
func (d *DB) SavePrompt(agentID int64, template, note, by string) (int, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(max(version),0)+1 FROM agent_prompts WHERE agent_id=$1`, agentID).Scan(&version); err != nil {
		return 0, err
	}
	var promptID int64
	if err := tx.QueryRow(`INSERT INTO agent_prompts(agent_id,version,template_text,note,updated_by) VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,'')) RETURNING id`,
		agentID, version, template, note, by).Scan(&promptID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE agents SET current_prompt_id=$1 WHERE id=$2`, promptID, agentID); err != nil {
		return 0, err
	}
	return version, tx.Commit()
}

type PromptVersion struct {
	Version   int       `json:"version"`
	Template  string    `json:"template_text"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"ts"`
}

func (d *DB) ListPromptVersions(agentID int64) ([]PromptVersion, error) {
	rows, err := d.Query(`SELECT version,template_text,COALESCE(note,''),created_at FROM agent_prompts WHERE agent_id=$1 ORDER BY version DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptVersion{}
	for rows.Next() {
		var v PromptVersion
		if err := rows.Scan(&v.Version, &v.Template, &v.Note, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---------- MCP servers ----------

type MCPServer struct {
	ID             int64           `json:"id"`
	Name           string          `json:"name"`
	Transport      string          `json:"transport"`
	Command        string          `json:"command,omitempty"`
	Args           json.RawMessage `json:"args"`
	Env            json.RawMessage `json:"env"`
	URL            string          `json:"url,omitempty"`
	Enabled        bool            `json:"enabled"`
	Insecure       bool            `json:"insecure"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	LastConnectAt  *time.Time      `json:"last_connect_at,omitempty"`
	LastConnectOK  *bool           `json:"last_connect_ok,omitempty"`
	LastConnectErr *string         `json:"last_connect_err,omitempty"`
	Tools          []string        `json:"tools,omitempty"`
	CachedTools    []MCPTool       `json:"-"`
}

func (d *DB) ListMCP() ([]*MCPServer, error) {
	rows, err := d.Query(`SELECT id,name,transport,COALESCE(command,''),args,env,COALESCE(url,''),enabled,insecure,COALESCE(timeout_seconds,120),last_connect_at,last_connect_ok,last_connect_err FROM mcp_servers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var out []*MCPServer
	for rows.Next() {
		var m MCPServer
		var args, env []byte
		if err := rows.Scan(&m.ID, &m.Name, &m.Transport, &m.Command, &args, &env, &m.URL,
			&m.Enabled, &m.Insecure, &m.TimeoutSeconds, &m.LastConnectAt, &m.LastConnectOK,
			&m.LastConnectErr); err != nil {
			rows.Close()
			return nil, err
		}
		m.Args, m.Env = args, env
		out = append(out, &m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, m := range out {
		detailed, _ := d.MCPToolsDetailed(m.ID) // best effort: empty until discovered
		m.CachedTools = detailed
		if len(detailed) > 0 {
			names := make([]string, len(detailed))
			for i, t := range detailed {
				names[i] = t.Name
			}
			m.Tools = names
		}
	}
	return out, nil
}

func (d *DB) MCPToolNames(serverID int64) ([]string, error) {
	rows, err := d.Query(`SELECT tool_name FROM mcp_tools_cache WHERE server_id=$1 ORDER BY tool_name`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

func (d *DB) MCPToolsDetailed(serverID int64) ([]MCPTool, error) {
	rows, err := d.Query(`SELECT tool_name, COALESCE(description,''), COALESCE(input_schema, schema, '{}'::jsonb) FROM mcp_tools_cache WHERE server_id=$1 ORDER BY tool_name`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPTool
	for rows.Next() {
		var t MCPTool
		var rawSchema []byte
		if err := rows.Scan(&t.Name, &t.Description, &rawSchema); err != nil {
			return nil, err
		}
		if len(rawSchema) > 0 {
			t.InputSchema = append(json.RawMessage(nil), rawSchema...)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveMCPTools replaces a server's cached discovery result.
func (d *DB) SaveMCPTools(serverID int64, tools []MCPTool) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM mcp_tools_cache WHERE server_id=$1`, serverID); err != nil {
		return err
	}
	for _, t := range tools {
		rawSchema := strings.TrimSpace(string(t.InputSchema))
		if rawSchema == "" || !json.Valid([]byte(rawSchema)) {
			rawSchema = "{}"
		}
		if _, err := tx.Exec(`INSERT INTO mcp_tools_cache(server_id, tool_name, description, schema, input_schema) VALUES ($1,$2,$3,$4::jsonb,$4::jsonb)
ON CONFLICT (server_id, tool_name) DO UPDATE SET description=EXCLUDED.description, schema=EXCLUDED.schema, input_schema=EXCLUDED.input_schema, discovered_at=now()`, serverID, t.Name, t.Description, rawSchema); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateMCPHealth records one connect result, skipping a no-change write.
func (d *DB) UpdateMCPHealth(id int64, ok bool, errMsg string) error {
	_, err := d.Exec(`UPDATE mcp_servers
		SET last_connect_at = now(), last_connect_ok = $2, last_connect_err = NULLIF($3, '')
		WHERE id = $1
		  AND (last_connect_ok IS DISTINCT FROM $2 OR last_connect_err IS DISTINCT FROM NULLIF($3, '') OR last_connect_at IS NULL)`,
		id, ok, errMsg)
	return err
}

func (d *DB) SaveMCP(m *MCPServer) (int64, error) {
	args, env := string(m.Args), string(m.Env)
	if args == "" {
		args = "[]"
	}
	if env == "" {
		env = "{}"
	}
	timeout := m.TimeoutSeconds
	if timeout <= 0 {
		timeout = 120
	}
	if m.ID == 0 {
		var id int64
		err := d.QueryRow(`INSERT INTO mcp_servers(name,transport,command,args,env,url,enabled,insecure,timeout_seconds) VALUES ($1,$2,NULLIF($3,''),$4,$5,NULLIF($6,''),$7,$8,$9) RETURNING id`,
			m.Name, m.Transport, m.Command, args, env, m.URL, m.Enabled, m.Insecure, timeout).Scan(&id)
		return id, err
	}
	_, err := d.Exec(`UPDATE mcp_servers SET name=$1,transport=$2,command=NULLIF($3,''),args=$4,env=$5,url=NULLIF($6,''),enabled=$7,insecure=$8,timeout_seconds=$9 WHERE id=$10`,
		m.Name, m.Transport, m.Command, args, env, m.URL, m.Enabled, m.Insecure, timeout, m.ID)
	return m.ID, err
}

func (d *DB) DeleteMCP(id int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_visibility WHERE resource_kind='mcp' AND resource_id=$1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM mcp_servers WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------- Skill visibility ----------

func (d *DB) AgentSkillNames(agentID int64) ([]string, error) {
	rows, err := d.Query(`SELECT skill_name FROM agent_skill_visibility WHERE agent_id=$1 AND enabled ORDER BY skill_name`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (d *DB) SkillAgents(skillName string) ([]int64, error) {
	rows, err := d.Query(`SELECT agent_id FROM agent_skill_visibility WHERE skill_name=$1 AND enabled`, skillName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (d *DB) SetAgentSkillVisibility(agentID int64, names []string) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_skill_visibility WHERE agent_id=$1`, agentID); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := tx.Exec(`INSERT INTO agent_skill_visibility(agent_id,skill_name,enabled) VALUES ($1,$2,true)
ON CONFLICT (agent_id,skill_name) DO UPDATE SET enabled=true`, agentID, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ToggleSkillVisibility(agentID int64, skillName string, on bool) error {
	if on {
		_, err := d.Exec(`INSERT INTO agent_skill_visibility(agent_id,skill_name,enabled) VALUES ($1,$2,true)
ON CONFLICT (agent_id,skill_name) DO UPDATE SET enabled=true`, agentID, skillName)
		return err
	}
	_, err := d.Exec(`DELETE FROM agent_skill_visibility WHERE agent_id=$1 AND skill_name=$2`, agentID, skillName)
	return err
}

func (d *DB) DeleteSkillVisibility(skillName string) error {
	_, err := d.Exec(`DELETE FROM agent_skill_visibility WHERE skill_name=$1`, skillName)
	return err
}

// ---------- Resource visibility ----------

func (d *DB) AgentVisible(agentID int64, kind string) ([]int64, error) {
	rows, err := d.Query(`SELECT resource_id FROM agent_visibility WHERE agent_id=$1 AND resource_kind=$2 AND enabled`, agentID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (d *DB) ResourceAgents(kind string, resourceID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT agent_id FROM agent_visibility WHERE resource_kind=$1 AND resource_id=$2 AND enabled`, kind, resourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (d *DB) SetAgentVisibilityKind(agentID int64, kind string, resourceIDs []int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_visibility WHERE agent_id=$1 AND resource_kind=$2`, agentID, kind); err != nil {
		return err
	}
	for _, resourceID := range resourceIDs {
		if _, err := tx.Exec(`INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,enabled) VALUES ($1,$2,$3,true)
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=true`, agentID, kind, resourceID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ToggleVisibility(agentID int64, kind string, resourceID int64, on bool) error {
	if on {
		_, err := d.Exec(`INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,enabled) VALUES ($1,$2,$3,true)
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=true`, agentID, kind, resourceID)
		return err
	}
	_, err := d.Exec(`DELETE FROM agent_visibility WHERE agent_id=$1 AND resource_kind=$2 AND resource_id=$3`, agentID, kind, resourceID)
	return err
}
