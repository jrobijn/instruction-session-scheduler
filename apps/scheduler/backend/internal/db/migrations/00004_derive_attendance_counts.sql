-- A student's attended sessions and no-shows are counted from their confirmed invitations to
-- completed sessions, so the stored counters go.

-- +goose Up
ALTER TABLE students DROP COLUMN attended_sessions;
ALTER TABLE students DROP COLUMN no_show_count;

-- +goose Down
ALTER TABLE students ADD COLUMN attended_sessions INTEGER NOT NULL DEFAULT 0;
ALTER TABLE students ADD COLUMN no_show_count INTEGER NOT NULL DEFAULT 0;
UPDATE students SET
  attended_sessions = (
    SELECT COUNT(*) FROM invitations inv
    JOIN training_sessions ts ON ts.id = inv.session_id
    WHERE inv.student_id = students.id AND inv.status = 'confirmed' AND ts.status = 'completed' AND inv.no_show = 0
  ),
  no_show_count = (
    SELECT COUNT(*) FROM invitations inv
    JOIN training_sessions ts ON ts.id = inv.session_id
    WHERE inv.student_id = students.id AND inv.status = 'confirmed' AND ts.status = 'completed' AND inv.no_show != 0
  );
