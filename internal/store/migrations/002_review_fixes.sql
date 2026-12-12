ALTER TABLE tasks ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE tasks ADD COLUMN paused INTEGER NOT NULL DEFAULT 0;
ALTER TABLE task_runs ADD COLUMN dispatch_when_disabled INTEGER NOT NULL DEFAULT 0;

-- Existing manual runs are explicit and remain runnable after a task is
-- paused or its schedule is exhausted.
UPDATE task_runs SET dispatch_when_disabled = 1 WHERE trigger = 'manual';

-- A once task is disabled in the same transaction that queues its final run.
-- Older databases may contain such queued runs, so allow them to execute.
UPDATE task_runs
SET dispatch_when_disabled = 1
WHERE trigger = 'schedule'
  AND task_id IN (
    SELECT id FROM tasks WHERE schedule_kind = 'once' AND next_run_at IS NULL
  );
