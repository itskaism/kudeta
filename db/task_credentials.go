// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// TaskCredential is a per-task test account, either declared by the user
// (source "user") or recorded by the agent after creating one ("agent").
// Passwords are AES-256-GCM encrypted at rest and decrypted on read.
type TaskCredential struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	Domain    string    `json:"domain"`
	Username  string    `json:"username"`
	Password  string    `json:"password"`
	Source    string    `json:"source"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TaskCredentialInput is one validated upsert payload.
type TaskCredentialInput struct {
	Domain   string
	Username string
	Password string
	Source   string
	Note     string
}

var ErrTaskCredentialInvalid = errors.New("credential domain and username are required")

func (in TaskCredentialInput) normalize() (TaskCredentialInput, error) {
	in.Domain = strings.TrimSpace(in.Domain)
	in.Username = strings.TrimSpace(in.Username)
	in.Password = strings.TrimSpace(in.Password)
	in.Note = strings.TrimSpace(in.Note)
	if in.Source != "agent" {
		in.Source = "user"
	}
	if in.Domain == "" || in.Username == "" {
		return in, ErrTaskCredentialInvalid
	}
	if in.Password == "" && in.Source == "agent" {
		return in, errors.New("agent-recorded credentials need the password that was set")
	}
	return in, nil
}

func taskCredentialAAD(taskID int64, domain, username string) string {
	return fmt.Sprintf("task_credentials:password:%d:%s:%s", taskID, domain, username)
}

// UpsertTaskCredential creates or refreshes the account keyed by task, domain
// and username. A blank note keeps the stored one.
func (d *DB) UpsertTaskCredential(taskID int64, in TaskCredentialInput) (TaskCredential, error) {
	in, err := in.normalize()
	if err != nil {
		return TaskCredential{}, err
	}
	aad := taskCredentialAAD(taskID, in.Domain, in.Username)
	sealed, err := encryptSecretAAD(in.Password, aad)
	if err != nil {
		return TaskCredential{}, fmt.Errorf("encrypt credential password: %w", err)
	}
	var credential TaskCredential
	err = d.QueryRow(`
INSERT INTO task_credentials (task_id, domain, username, password, source, note)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (task_id, domain, username) DO UPDATE
SET password=EXCLUDED.password,
    source=EXCLUDED.source,
    note=CASE WHEN EXCLUDED.note='' THEN task_credentials.note ELSE EXCLUDED.note END,
    updated_at=now()
RETURNING id, task_id, domain, username, password, source, note, created_at, updated_at`,
		taskID, in.Domain, in.Username, sealed, in.Source, in.Note).
		Scan(&credential.ID, &credential.TaskID, &credential.Domain, &credential.Username,
			&credential.Password, &credential.Source, &credential.Note,
			&credential.CreatedAt, &credential.UpdatedAt)
	if err != nil {
		return TaskCredential{}, err
	}
	plain, err := decryptSecretAAD(credential.Password, taskCredentialAAD(credential.TaskID, credential.Domain, credential.Username))
	if err != nil {
		return TaskCredential{}, fmt.Errorf("credential %d password: %w", credential.ID, err)
	}
	credential.Password = plain
	return credential, nil
}

// TaskCredentials lists a task's accounts oldest first.
func (d *DB) TaskCredentials(taskID int64) ([]TaskCredential, error) {
	rows, err := d.Query(`SELECT id, task_id, domain, username, password, source, note, created_at, updated_at
FROM task_credentials WHERE task_id=$1 ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskCredential
	for rows.Next() {
		var credential TaskCredential
		if err := rows.Scan(&credential.ID, &credential.TaskID, &credential.Domain, &credential.Username,
			&credential.Password, &credential.Source, &credential.Note,
			&credential.CreatedAt, &credential.UpdatedAt); err != nil {
			return nil, err
		}
		plain, err := decryptSecretAAD(credential.Password, taskCredentialAAD(credential.TaskID, credential.Domain, credential.Username))
		if err != nil {
			return nil, fmt.Errorf("credential %d password: %w", credential.ID, err)
		}
		credential.Password = plain
		out = append(out, credential)
	}
	return out, rows.Err()
}

// DeleteTaskCredential removes one account scoped to its task.
func (d *DB) DeleteTaskCredential(taskID, id int64) error {
	tag, err := d.Exec(`DELETE FROM task_credentials WHERE id=$1 AND task_id=$2`, id, taskID)
	if err != nil {
		return err
	}
	if n, _ := tag.RowsAffected(); n == 0 {
		return errors.New("credential not found")
	}
	return nil
}

func (s *ExplorationStore) UpsertTaskCredential(taskID int64, in TaskCredentialInput) (TaskCredential, error) {
	return s.db.UpsertTaskCredential(taskID, in)
}

func (s *ExplorationStore) TaskCredentials(taskID int64) ([]TaskCredential, error) {
	return s.db.TaskCredentials(taskID)
}
