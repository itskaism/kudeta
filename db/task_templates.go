// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxTaskTemplateNameRunes = 120
	MaxTaskTemplateTextRunes = 16000
)

var (
	ErrTaskTemplateInvalid      = errors.New("invalid task template")
	ErrTaskTemplateNameConflict = errors.New("task template name already exists")
	ErrTaskTemplateNotFound     = errors.New("task template not found")
)

// TaskTemplate is a reusable task preset: description, goal, optional category
// and task-level intercept rules.
type TaskTemplate struct {
	ID             int64                    `json:"id"`
	Name           string                   `json:"name"`
	NKey           string                   `json:"-"`
	Description    string                   `json:"description"`
	Goal           string                   `json:"goal"`
	CategoryID     *int64                   `json:"category_id"`
	InterceptRules []TaskInterceptRuleInput `json:"intercept_rules"`
	CreatedAt      time.Time                `json:"created_at"`
	UpdatedAt      time.Time                `json:"updated_at"`
}

// TaskTemplateInput is the normalized create/update payload.
type TaskTemplateInput struct {
	Name           string
	Description    string
	Goal           string
	CategoryID     *int64
	InterceptRules []TaskInterceptRuleInput
}

// TaskTemplatePatch changes only the fields flagged as set.
type TaskTemplatePatch struct {
	Name              *string
	Description       *string
	Goal              *string
	CategoryID        *int64
	SetCategoryID     bool
	InterceptRules    []TaskInterceptRuleInput
	SetInterceptRules bool
}

const taskTemplateCols = `id, name, nkey, description, goal, category_id, intercept_rules, created_at, updated_at`

func scanTaskTemplate(row interface{ Scan(...any) error }) (TaskTemplate, error) {
	var template TaskTemplate
	var rules []byte
	if err := row.Scan(&template.ID, &template.Name, &template.NKey, &template.Description,
		&template.Goal, &template.CategoryID, &rules, &template.CreatedAt, &template.UpdatedAt); err != nil {
		return template, err
	}
	template.InterceptRules = []TaskInterceptRuleInput{}
	if len(rules) > 0 {
		if err := json.Unmarshal(rules, &template.InterceptRules); err != nil {
			return template, err
		}
		if template.InterceptRules == nil {
			template.InterceptRules = []TaskInterceptRuleInput{}
		}
	}
	return template, nil
}

func marshalTemplateRules(rules []TaskInterceptRuleInput) ([]byte, error) {
	if rules == nil {
		rules = []TaskInterceptRuleInput{}
	}
	return json.Marshal(rules)
}

func templateDisplayName(name string) string { return strings.Join(strings.Fields(name), " ") }

func templateNaturalKey(name string) string { return strings.ToLower(templateDisplayName(name)) }

func validateTemplateText(label, value string, maxRunes int) error {
	if value == "" {
		return fmt.Errorf("%w: %s is required", ErrTaskTemplateInvalid, label)
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return fmt.Errorf("%w: %s exceeds %d characters", ErrTaskTemplateInvalid, label, maxRunes)
	}
	return nil
}

func normalizeTaskTemplateInput(in TaskTemplateInput) (TaskTemplateInput, string, error) {
	in.Name = templateDisplayName(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.Goal = strings.TrimSpace(in.Goal)
	if err := validateTemplateText("name", in.Name, MaxTaskTemplateNameRunes); err != nil {
		return in, "", err
	}
	if err := validateTemplateText("description", in.Description, MaxTaskTemplateTextRunes); err != nil {
		return in, "", err
	}
	if err := validateTemplateText("goal", in.Goal, MaxTaskTemplateTextRunes); err != nil {
		return in, "", err
	}
	return in, templateNaturalKey(in.Name), nil
}

func normalizeTaskTemplatePatch(patch TaskTemplatePatch) (TaskTemplatePatch, *string, error) {
	if patch.Name == nil && patch.Description == nil && patch.Goal == nil &&
		!patch.SetCategoryID && !patch.SetInterceptRules {
		return patch, nil, fmt.Errorf("%w: no fields supplied", ErrTaskTemplateInvalid)
	}
	var nkey *string
	if patch.Name != nil {
		name := templateDisplayName(*patch.Name)
		if err := validateTemplateText("name", name, MaxTaskTemplateNameRunes); err != nil {
			return patch, nil, err
		}
		key := templateNaturalKey(name)
		patch.Name = &name
		nkey = &key
	}
	if patch.Description != nil {
		value := strings.TrimSpace(*patch.Description)
		if err := validateTemplateText("description", value, MaxTaskTemplateTextRunes); err != nil {
			return patch, nil, err
		}
		patch.Description = &value
	}
	if patch.Goal != nil {
		value := strings.TrimSpace(*patch.Goal)
		if err := validateTemplateText("goal", value, MaxTaskTemplateTextRunes); err != nil {
			return patch, nil, err
		}
		patch.Goal = &value
	}
	return patch, nkey, nil
}

// CreateTaskTemplate inserts one preset and reports a duplicate natural key.
func (d *DB) CreateTaskTemplate(in TaskTemplateInput) (*TaskTemplate, error) {
	in, nkey, err := normalizeTaskTemplateInput(in)
	if err != nil {
		return nil, err
	}
	rules, err := marshalTemplateRules(in.InterceptRules)
	if err != nil {
		return nil, err
	}
	template, err := scanTaskTemplate(d.QueryRow(`
INSERT INTO task_templates(name, nkey, description, goal, category_id, intercept_rules)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (nkey) DO NOTHING
RETURNING `+taskTemplateCols, in.Name, nkey, in.Description, in.Goal, in.CategoryID, rules))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTaskTemplateNameConflict
	}
	if err != nil {
		return nil, err
	}
	return &template, nil
}

// ListTaskTemplates returns the most recently maintained presets first.
func (d *DB) ListTaskTemplates() ([]*TaskTemplate, error) {
	rows, err := d.Query(`SELECT ` + taskTemplateCols + ` FROM task_templates
ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TaskTemplate{}
	for rows.Next() {
		template, err := scanTaskTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, &template)
	}
	return out, rows.Err()
}

// GetTaskTemplate returns nil when the id is absent.
func (d *DB) GetTaskTemplate(id int64) (*TaskTemplate, error) {
	template, err := scanTaskTemplate(d.QueryRow(`SELECT `+taskTemplateCols+` FROM task_templates WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &template, nil
}

// UpdateTaskTemplate replaces every editable field.
func (d *DB) UpdateTaskTemplate(id int64, in TaskTemplateInput) (*TaskTemplate, error) {
	in, _, err := normalizeTaskTemplateInput(in)
	if err != nil {
		return nil, err
	}
	return d.PatchTaskTemplate(id, TaskTemplatePatch{
		Name: &in.Name, Description: &in.Description, Goal: &in.Goal,
	})
}

// PatchTaskTemplate applies only the supplied fields in one UPDATE.
func (d *DB) PatchTaskTemplate(id int64, patch TaskTemplatePatch) (*TaskTemplate, error) {
	patch, nkey, err := normalizeTaskTemplatePatch(patch)
	if err != nil {
		return nil, err
	}
	rules, err := marshalTemplateRules(patch.InterceptRules)
	if err != nil {
		return nil, err
	}
	template, err := scanTaskTemplate(d.QueryRow(`UPDATE task_templates SET
 name=CASE WHEN $2 THEN $3::text ELSE name END,
 nkey=CASE WHEN $2 THEN $4::text ELSE nkey END,
 description=CASE WHEN $5 THEN $6::text ELSE description END,
 goal=CASE WHEN $7 THEN $8::text ELSE goal END,
 category_id=CASE WHEN $9 THEN $10::bigint ELSE category_id END,
 intercept_rules=CASE WHEN $11 THEN $12::jsonb ELSE intercept_rules END
WHERE id=$1
RETURNING `+taskTemplateCols,
		id, patch.Name != nil, patch.Name, nkey,
		patch.Description != nil, patch.Description,
		patch.Goal != nil, patch.Goal,
		patch.SetCategoryID, patch.CategoryID,
		patch.SetInterceptRules, rules))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTaskTemplateNotFound
	}
	if isUniqueViolation(err) {
		return nil, ErrTaskTemplateNameConflict
	}
	if err != nil {
		return nil, err
	}
	return &template, nil
}

// DeleteTaskTemplate removes one preset and reports whether it existed.
func (d *DB) DeleteTaskTemplate(id int64) (bool, error) {
	res, err := d.Exec(`DELETE FROM task_templates WHERE id=$1`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
