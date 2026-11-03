package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

var _ app.TaskRunRepository = (*Store)(nil)

func (s *Store) CreateTaskRun(ctx context.Context, run domain.TaskRun, event domain.Event) error {
	if event.TaskRunID != run.ID {
		return fmt.Errorf("creation event task run ID %q does not match run %q", event.TaskRunID, run.ID)
	}
	snapshot, err := json.Marshal(run.Workflow)
	if err != nil {
		return fmt.Errorf("encode workflow snapshot: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create task run: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		"INSERT INTO tasks (id, input, created_at) VALUES (?, ?, ?)",
		run.Task.ID, run.Task.Input, run.Task.CreatedAt.UnixNano(),
	); err != nil {
		return fmt.Errorf("insert task: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_runs
		(id, task_id, workflow_snapshot, project, base_commit, status, current_step, created_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.Task.ID, snapshot, run.Project, run.BaseCommit, run.Status, run.CurrentStep,
		run.CreatedAt.UnixNano(), nullableUnixNano(run.CompletedAt),
	); err != nil {
		return fmt.Errorf("insert task run: %w", err)
	}
	if err := insertSteps(ctx, tx, run); err != nil {
		return err
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create task run: %w", err)
	}
	return nil
}

func (s *Store) GetTaskRun(ctx context.Context, id string) (domain.TaskRun, error) {
	var run domain.TaskRun
	var snapshot []byte
	var createdAt int64
	var taskCreatedAt int64
	var completedAt sql.NullInt64

	err := s.db.QueryRowContext(ctx, `SELECT
		r.id, r.project, r.base_commit, r.workflow_snapshot, r.status, r.current_step, r.created_at, r.completed_at,
		t.id, t.input, t.created_at
		FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.id = ?`, id).Scan(
		&run.ID, &run.Project, &run.BaseCommit, &snapshot, &run.Status, &run.CurrentStep, &createdAt, &completedAt,
		&run.Task.ID, &run.Task.Input, &taskCreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TaskRun{}, fmt.Errorf("%w: %s", app.ErrTaskRunNotFound, id)
	}
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("get task run: %w", err)
	}

	run.CreatedAt = time.Unix(0, createdAt).UTC()
	run.Task.CreatedAt = time.Unix(0, taskCreatedAt).UTC()
	if completedAt.Valid {
		value := time.Unix(0, completedAt.Int64).UTC()
		run.CompletedAt = &value
	}
	if err := json.Unmarshal(snapshot, &run.Workflow); err != nil {
		return domain.TaskRun{}, fmt.Errorf("decode workflow snapshot: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT id, step_id, status, result_summary, error
		FROM step_runs WHERE task_run_id = ? ORDER BY position`, id)
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("query step runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var step domain.StepRun
		step.RunID = id
		if err := rows.Scan(&step.ID, &step.StepID, &step.Status, &step.ResultSummary, &step.Error); err != nil {
			return domain.TaskRun{}, fmt.Errorf("scan step run: %w", err)
		}
		run.Steps = append(run.Steps, step)
	}
	if err := rows.Err(); err != nil {
		return domain.TaskRun{}, fmt.Errorf("read step runs: %w", err)
	}
	return run, nil
}

func (s *Store) SaveTaskRun(ctx context.Context, run domain.TaskRun, event domain.Event) error {
	if event.TaskRunID != run.ID {
		return fmt.Errorf("event task run ID %q does not match run %q", event.TaskRunID, run.ID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save task run: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `UPDATE task_runs
		SET status = ?, current_step = ?, completed_at = ? WHERE id = ?`,
		run.Status, run.CurrentStep, nullableUnixNano(run.CompletedAt), run.ID,
	)
	if err != nil {
		return fmt.Errorf("update task run: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check updated task run: %w", err)
	}
	if updated == 0 {
		return fmt.Errorf("%w: %s", app.ErrTaskRunNotFound, run.ID)
	}

	for _, step := range run.Steps {
		if _, err := tx.ExecContext(ctx, `UPDATE step_runs
			SET status = ?, result_summary = ?, error = ? WHERE id = ? AND task_run_id = ?`,
			step.Status, step.ResultSummary, step.Error, step.ID, run.ID,
		); err != nil {
			return fmt.Errorf("update step run %q: %w", step.ID, err)
		}
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save task run: %w", err)
	}
	return nil
}

func (s *Store) TaskRunEvents(ctx context.Context, taskRunID string) ([]domain.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, type, data, created_at
		FROM events WHERE task_run_id = ? ORDER BY created_at, rowid`, taskRunID)
	if err != nil {
		return nil, fmt.Errorf("query task run events: %w", err)
	}
	defer rows.Close()

	var events []domain.Event
	for rows.Next() {
		event := domain.Event{TaskRunID: taskRunID}
		var createdAt int64
		if err := rows.Scan(&event.ID, &event.Type, &event.Data, &createdAt); err != nil {
			return nil, fmt.Errorf("scan task run event: %w", err)
		}
		event.CreatedAt = time.Unix(0, createdAt).UTC()
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task run events: %w", err)
	}
	return events, nil
}

// HasActiveTaskRun reports whether the project already has a queued, running,
// or waiting run. Worktree-less runs execute directly in the project path, so
// submission refuses to add a second one.
func (s *Store) HasActiveTaskRun(ctx context.Context, project string) (bool, error) {
	active := []domain.RunStatus{
		domain.RunQueued,
		domain.RunRunning,
		domain.RunWaitingForUser,
	}

	conditions := make([]string, len(active))
	args := []any{project}
	for position, status := range active {
		conditions[position] = "?"
		args = append(args, status)
	}
	query := fmt.Sprintf(
		"SELECT EXISTS(SELECT 1 FROM task_runs WHERE project = ? AND status IN (%s))",
		strings.Join(conditions, ", "),
	)

	var exists bool
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&exists); err != nil {
		return false, fmt.Errorf("check active run for project %q: %w", project, err)
	}
	return exists, nil
}

func insertSteps(ctx context.Context, tx *sql.Tx, run domain.TaskRun) error {
	for position, step := range run.Steps {
		if _, err := tx.ExecContext(ctx, `INSERT INTO step_runs
			(id, task_run_id, position, step_id, status, result_summary, error)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			step.ID, run.ID, position, step.StepID, step.Status, step.ResultSummary, step.Error,
		); err != nil {
			return fmt.Errorf("insert step run %q: %w", step.ID, err)
		}
	}
	return nil
}

func insertEvent(ctx context.Context, tx *sql.Tx, event domain.Event) error {
	data := event.Data
	if len(data) == 0 {
		data = []byte("{}")
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO events (id, task_run_id, type, data, created_at) VALUES (?, ?, ?, ?, ?)",
		event.ID, event.TaskRunID, event.Type, data, event.CreatedAt.UnixNano(),
	); err != nil {
		return fmt.Errorf("insert event %q: %w", event.ID, err)
	}
	return nil
}

func nullableUnixNano(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}
