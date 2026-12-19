package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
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

	title := run.Task.Title
	if title == "" {
		title = domain.DeriveTaskTitle(run.Task.Input)
	}
	slug := run.Task.Slug
	if slug == "" {
		slug = domain.DeriveTaskSlug(title)
	}

	if _, err := tx.ExecContext(ctx,
		"INSERT INTO tasks (id, title, slug, input, created_at) VALUES (?, ?, ?, ?, ?)",
		run.Task.ID, title, slug, run.Task.Input, run.Task.CreatedAt.UnixNano(),
	); err != nil {
		return fmt.Errorf("insert task: %w", err)
	}
	metadata, err := json.Marshal(metadataOrDefault(run.Metadata))
	if err != nil {
		return fmt.Errorf("encode execution metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_runs
		(id, task_id, workflow_snapshot, project, base_commit, source, execution_metadata, status, current_step, created_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.Task.ID, snapshot, run.Project, run.BaseCommit, run.Source, metadata, run.Status, run.CurrentStep,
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
	s.signalEvents()
	return nil
}

// StartTaskRun atomically claims a queued run for execution: the transition to
// running and the run_started event happen in one transaction, and the
// conditional WHERE status = 'queued' makes the claim a compare-and-swap, so
// only one concurrent caller can start the same run. A lost claim is
// indistinguishable from a run that already moved on.
func (s *Store) StartTaskRun(ctx context.Context, claim domain.TaskRun) (domain.TaskRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("begin start task run: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx,
		"UPDATE task_runs SET status = ? WHERE id = ? AND status = ?",
		domain.RunRunning, claim.ID, domain.RunQueued,
	)
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("claim task run %q: %w", claim.ID, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("check claim for task run %q: %w", claim.ID, err)
	}
	if updated == 0 {
		return domain.TaskRun{}, app.ErrRunNotClaimed
	}

	if err := tx.Commit(); err != nil {
		return domain.TaskRun{}, fmt.Errorf("commit start task run: %w", err)
	}

	run, err := s.GetTaskRun(ctx, claim.ID)
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("reload claimed run: %w", err)
	}
	run.Status = domain.RunRunning
	return run, nil
}

const minRunIDPrefixLength = 6

func (s *Store) GetTaskRun(ctx context.Context, idOrSlug string) (domain.TaskRun, error) {
	if idOrSlug == "" {
		return domain.TaskRun{}, fmt.Errorf("%w: %s", app.ErrTaskRunNotFound, idOrSlug)
	}

	runs, err := s.listTaskRuns(ctx, "r.id = ?", idOrSlug)
	if err != nil {
		return domain.TaskRun{}, err
	}
	if len(runs) > 0 {
		return runs[0], nil
	}

	bySlug, err := s.listTaskRunsOrdered(ctx, "t.slug = ?", "r.created_at DESC, r.rowid DESC LIMIT 1", idOrSlug)
	if err != nil {
		return domain.TaskRun{}, err
	}
	if len(bySlug) > 0 {
		return bySlug[0], nil
	}

	if len(idOrSlug) >= minRunIDPrefixLength {
		byPrefix, err := s.listTaskRuns(ctx, "SUBSTR(r.id, 1, ?) = ?", len(idOrSlug), idOrSlug)
		if err != nil {
			return domain.TaskRun{}, err
		}
		if len(byPrefix) == 1 {
			return byPrefix[0], nil
		}
	}

	return domain.TaskRun{}, fmt.Errorf("%w: %s", app.ErrTaskRunNotFound, idOrSlug)
}

// ListTaskRuns returns all runs in reverse creation order, newest first.
func (s *Store) ListTaskRuns(ctx context.Context) ([]domain.TaskRun, error) {
	return s.listTaskRunsOrdered(ctx, "1 = 1", "r.created_at DESC, r.id DESC")
}

// ListTaskRunsByStatus returns runs in creation order, oldest first.
func (s *Store) ListTaskRunsByStatus(ctx context.Context, status domain.RunStatus) ([]domain.TaskRun, error) {
	return s.listTaskRuns(ctx, "r.status = ?", status)
}

// CountActiveTaskRuns counts running and waiting runs. Waiting runs keep their
// capacity slot while a user decides what happens next.
func (s *Store) CountActiveTaskRuns(ctx context.Context) (int, error) {
	activeStatuses := []domain.RunStatus{
		domain.RunRunning,
		domain.RunWaitingForUser,
	}

	conditions := make([]string, len(activeStatuses))
	args := make([]any, 0, len(activeStatuses))
	for position, status := range activeStatuses {
		conditions[position] = "?"
		args = append(args, status)
	}
	query := fmt.Sprintf(
		"SELECT COUNT(*) FROM task_runs WHERE status IN (%s)",
		strings.Join(conditions, ", "),
	)

	var count int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active runs: %w", err)
	}
	return count, nil
}

// CountActiveRunsByProject counts queued, running, and waiting-with-user runs
// for one project.
func (s *Store) CountActiveRunsByProject(ctx context.Context, project string) (int, error) {
	query := `SELECT COUNT(*) FROM task_runs
		WHERE project = ? AND status IN ('queued', 'running', 'waiting_for_user')`
	var count int
	if err := s.db.QueryRowContext(ctx, query, project).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active runs for project %q: %w", project, err)
	}
	return count, nil
}

const taskRunColumns = `r.id, r.project, r.base_commit, r.source, r.execution_metadata, r.workflow_snapshot, r.status, r.current_step, r.created_at, r.completed_at,
	t.id, t.title, t.slug, t.input, t.created_at`

func (s *Store) listTaskRuns(ctx context.Context, condition string, args ...any) ([]domain.TaskRun, error) {
	return s.listTaskRunsOrdered(ctx, condition, "r.created_at, r.id", args...)
}

func (s *Store) listTaskRunsOrdered(ctx context.Context, condition, orderBy string, args ...any) ([]domain.TaskRun, error) {
	query := fmt.Sprintf(
		"SELECT %s FROM task_runs r JOIN tasks t ON t.id = r.task_id WHERE %s ORDER BY %s",
		taskRunColumns, condition, orderBy,
	)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query task runs: %w", err)
	}
	defer rows.Close()

	var runs []domain.TaskRun
	for rows.Next() {
		run, err := scanTaskRunRow(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task runs: %w", err)
	}
	for position := range runs {
		if err := s.loadSteps(ctx, &runs[position]); err != nil {
			return nil, err
		}
	}
	return runs, nil
}

// scanTaskRunRow maps one joined task_runs/tasks row into a TaskRun.
func scanTaskRunRow(row interface {
	Scan(dest ...any) error
}) (domain.TaskRun, error) {
	var run domain.TaskRun
	var snapshot []byte
	var metadata []byte
	var createdAt int64
	var taskCreatedAt int64
	var completedAt sql.NullInt64

	if err := row.Scan(
		&run.ID, &run.Project, &run.BaseCommit, &run.Source, &metadata, &snapshot, &run.Status, &run.CurrentStep, &createdAt, &completedAt,
		&run.Task.ID, &run.Task.Title, &run.Task.Slug, &run.Task.Input, &taskCreatedAt,
	); err != nil {
		return domain.TaskRun{}, fmt.Errorf("scan task run: %w", err)
	}
	if run.Task.Title == "" {
		run.Task.Title = domain.DeriveTaskTitle(run.Task.Input)
		run.Task.Slug = domain.DeriveTaskSlug(run.Task.Title)
	} else if run.Task.Slug == "" {
		run.Task.Slug = domain.DeriveTaskSlug(run.Task.Title)
	}
	run.Metadata = map[string]string{}
	if err := json.Unmarshal(metadata, &run.Metadata); err != nil {
		return domain.TaskRun{}, fmt.Errorf("decode execution metadata: %w", err)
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
	return run, nil
}

func (s *Store) loadSteps(ctx context.Context, run *domain.TaskRun) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, step_id, status, attempts, result_summary, error
		FROM step_runs WHERE task_run_id = ? ORDER BY position`, run.ID)
	if err != nil {
		return fmt.Errorf("query step runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var step domain.StepRun
		step.RunID = run.ID
		if err := rows.Scan(&step.ID, &step.StepID, &step.Status, &step.Attempts, &step.ResultSummary, &step.Error); err != nil {
			return fmt.Errorf("scan step run: %w", err)
		}
		run.Steps = append(run.Steps, step)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read step runs: %w", err)
	}
	return nil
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

	metadata, err := json.Marshal(metadataOrDefault(run.Metadata))
	if err != nil {
		return fmt.Errorf("encode execution metadata: %w", err)
	}
	snapshot, err := json.Marshal(run.Workflow)
	if err != nil {
		return fmt.Errorf("encode workflow snapshot: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE task_runs
		SET status = ?, current_step = ?, completed_at = ?, execution_metadata = ?, workflow_snapshot = ? WHERE id = ?`,
		run.Status, run.CurrentStep, nullableUnixNano(run.CompletedAt), metadata, snapshot, run.ID,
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

	title := run.Task.Title
	if title == "" {
		title = domain.DeriveTaskTitle(run.Task.Input)
	}
	slug := run.Task.Slug
	if slug == "" {
		slug = domain.DeriveTaskSlug(title)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE tasks SET title = ?, slug = ? WHERE id = (SELECT task_id FROM task_runs WHERE id = ?)`,
		title, slug, run.ID,
	); err != nil {
		return fmt.Errorf("update task title and slug: %w", err)
	}

	// Workflow selection can replace the whole plan, so step rows missing
	// from run.Steps are deleted and unknown ones are inserted rather than
	// skipped: saving must produce exactly the run that was passed in.
	keep := make([]string, len(run.Steps))
	args := []any{run.ID}
	for position, step := range run.Steps {
		keep[position] = "?"
		args = append(args, step.ID)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM step_runs WHERE task_run_id = ? AND id NOT IN (%s)", strings.Join(keep, ", "),
	), args...); err != nil {
		return fmt.Errorf("delete replaced step runs: %w", err)
	}
	for position, step := range run.Steps {
		result, err := tx.ExecContext(ctx, `UPDATE step_runs
			SET status = ?, attempts = ?, result_summary = ?, error = ? WHERE id = ? AND task_run_id = ?`,
			step.Status, step.Attempts, step.ResultSummary, step.Error, step.ID, run.ID,
		)
		if err != nil {
			return fmt.Errorf("update step run %q: %w", step.ID, err)
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check updated step run %q: %w", step.ID, err)
		}
		if updated == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO step_runs
				(id, task_run_id, position, step_id, status, attempts, result_summary, error)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				step.ID, run.ID, position, step.StepID, step.Status, step.Attempts, step.ResultSummary, step.Error,
			); err != nil {
				return fmt.Errorf("insert step run %q: %w", step.ID, err)
			}
		}
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save task run: %w", err)
	}
	s.signalEvents()
	return nil
}

// DeleteTaskRun removes a run and its dependent events, step runs, and task in
// child-to-parent order within a single transaction, and stores the deletion
// event, which outlives the run.
func (s *Store) DeleteTaskRun(ctx context.Context, id string, event domain.Event) error {
	if event.TaskRunID != id {
		return fmt.Errorf("deletion event task run ID %q does not match run %q", event.TaskRunID, id)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete task run: %w", err)
	}
	defer tx.Rollback()

	var taskID string
	if err := tx.QueryRowContext(ctx, "SELECT task_id FROM task_runs WHERE id = ?", id).Scan(&taskID); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("%w: %s", app.ErrTaskRunNotFound, id)
		}
		return fmt.Errorf("lookup task for run %q: %w", id, err)
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE task_run_id = ?", id); err != nil {
		return fmt.Errorf("delete events for run %q: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM step_runs WHERE task_run_id = ?", id); err != nil {
		return fmt.Errorf("delete step runs for run %q: %w", id, err)
	}
	// The deletion event is stored while the run row still exists, so it
	// copies the run's source like every other event.
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM task_runs WHERE id = ?", id); err != nil {
		return fmt.Errorf("delete task run %q: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", taskID); err != nil {
		return fmt.Errorf("delete task %q for run %q: %w", taskID, id, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete task run: %w", err)
	}
	s.signalEvents()
	return nil
}

func (s *Store) TaskRunEvents(ctx context.Context, taskRunID string) ([]domain.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, id, type, source, data, created_at
		FROM events WHERE task_run_id = ? ORDER BY created_at, rowid`, taskRunID)
	if err != nil {
		return nil, fmt.Errorf("query task run events: %w", err)
	}
	defer rows.Close()

	var events []domain.Event
	for rows.Next() {
		event := domain.Event{TaskRunID: taskRunID}
		var createdAt int64
		if err := rows.Scan(&event.Seq, &event.ID, &event.Type, &event.Source, &event.Data, &createdAt); err != nil {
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
			(id, task_run_id, position, step_id, status, attempts, result_summary, error)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			step.ID, run.ID, position, step.StepID, step.Status, step.Attempts, step.ResultSummary, step.Error,
		); err != nil {
			return fmt.Errorf("insert step run %q: %w", step.ID, err)
		}
	}
	return nil
}

// insertEvent stores an event with a copy of its run's source, read from the
// run row in the same transaction, so callers never pass the source along.
func insertEvent(ctx context.Context, tx *sql.Tx, event domain.Event) error {
	data := event.Data
	if len(data) == 0 {
		data = []byte("{}")
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO events (id, task_run_id, type, source, data, created_at)
		VALUES (?, ?, ?, COALESCE((SELECT source FROM task_runs WHERE id = ?), ''), ?, ?)`,
		event.ID, event.TaskRunID, event.Type, event.TaskRunID, data, event.CreatedAt.UnixNano(),
	); err != nil {
		return fmt.Errorf("insert event %q: %w", event.ID, err)
	}
	return nil
}

// metadataOrDefault replaces a nil metadata map with the empty document, so
// stored execution metadata is always a valid JSON object.
func metadataOrDefault(metadata map[string]string) map[string]string {
	if metadata == nil {
		return map[string]string{}
	}
	return metadata
}

func nullableUnixNano(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}
