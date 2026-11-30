-- An invitation is sending until the mail server has accepted its email, then invited; one
-- whose email could not be sent gets the status email_failed, so the admin sees it and can
-- resend the email. That makes email_sent redundant, so it goes: existing invited invitations
-- were all sent. admin_cancelled is renamed withdrawn, the word the UI uses, so it can't be
-- mistaken for cancelled (by the student). SQLite can't change a CHECK constraint in place,
-- so the table is rebuilt. Foreign keys are off meanwhile, so dropping the old table doesn't delete the
-- notifications that reference it; PRAGMA foreign_keys can't change inside a transaction,
-- hence NO TRANSACTION and the explicit one below.

-- +goose NO TRANSACTION

-- +goose Up
PRAGMA foreign_keys = OFF;
BEGIN;
CREATE TABLE invitations_new (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id INTEGER NOT NULL REFERENCES training_sessions(id) ON DELETE CASCADE,
  student_id INTEGER NOT NULL REFERENCES students(id) ON DELETE CASCADE,
  timeslot_id INTEGER NOT NULL REFERENCES timeslots(id) ON DELETE CASCADE,
  slot_id INTEGER NOT NULL REFERENCES session_slots(id) ON DELETE CASCADE,
  token TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL DEFAULT 'scheduled' CHECK(status IN ('scheduled','sending','invited','email_failed','confirmed','declined','expired','invalidated','cancelled','withdrawn')),
  discipline_id INTEGER REFERENCES disciplines(id) ON DELETE SET NULL,
  group_id INTEGER REFERENCES groups(id) ON DELETE SET NULL,
  no_show INTEGER NOT NULL DEFAULT 0,
  invited_at TEXT NOT NULL DEFAULT (datetime('now')),
  responded_at TEXT,
  decision_log TEXT
);
INSERT INTO invitations_new (id, session_id, student_id, timeslot_id, slot_id, token, status, discipline_id, group_id, no_show, invited_at, responded_at, decision_log)
  SELECT id, session_id, student_id, timeslot_id, slot_id, token,
    CASE WHEN status = 'admin_cancelled' THEN 'withdrawn' ELSE status END,
    discipline_id, group_id, no_show, invited_at, responded_at, decision_log
  FROM invitations;
DROP TABLE invitations;
ALTER TABLE invitations_new RENAME TO invitations;
COMMIT;
PRAGMA foreign_keys = ON;

-- +goose Down
-- An invitation that is sending or whose email failed goes back to invited, unsent: it keeps
-- its spot, and expires as if the email had been sent. withdrawn goes back to admin_cancelled.
-- email_sent comes back: 1 for every invitation that is or was invited.
PRAGMA foreign_keys = OFF;
BEGIN;
CREATE TABLE invitations_new (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id INTEGER NOT NULL REFERENCES training_sessions(id) ON DELETE CASCADE,
  student_id INTEGER NOT NULL REFERENCES students(id) ON DELETE CASCADE,
  timeslot_id INTEGER NOT NULL REFERENCES timeslots(id) ON DELETE CASCADE,
  slot_id INTEGER NOT NULL REFERENCES session_slots(id) ON DELETE CASCADE,
  token TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL DEFAULT 'scheduled' CHECK(status IN ('scheduled','invited','confirmed','declined','expired','invalidated','cancelled','admin_cancelled')),
  discipline_id INTEGER REFERENCES disciplines(id) ON DELETE SET NULL,
  group_id INTEGER REFERENCES groups(id) ON DELETE SET NULL,
  email_sent INTEGER NOT NULL DEFAULT 0,
  no_show INTEGER NOT NULL DEFAULT 0,
  invited_at TEXT NOT NULL DEFAULT (datetime('now')),
  responded_at TEXT,
  decision_log TEXT
);
INSERT INTO invitations_new (id, session_id, student_id, timeslot_id, slot_id, token, status, discipline_id, group_id, email_sent, no_show, invited_at, responded_at, decision_log)
  SELECT id, session_id, student_id, timeslot_id, slot_id, token,
    CASE status WHEN 'sending' THEN 'invited' WHEN 'email_failed' THEN 'invited' WHEN 'withdrawn' THEN 'admin_cancelled' ELSE status END,
    discipline_id, group_id,
    CASE WHEN status IN ('scheduled', 'sending', 'email_failed') THEN 0 ELSE 1 END,
    no_show, invited_at, responded_at, decision_log
  FROM invitations;
DROP TABLE invitations;
ALTER TABLE invitations_new RENAME TO invitations;
COMMIT;
PRAGMA foreign_keys = ON;
