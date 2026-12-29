-- The schema on MariaDB. It continues the five SQLite migrations, which it replaces; data from
-- a SQLite database comes over with the import command.
--
-- Text compares case-insensitively and accent-sensitively (utf8mb4_uca1400_as_ci), so emails
-- and names are unique regardless of case. Invitation tokens compare byte for byte.
-- Timestamps are UTC DATETIMEs. Unique keys are named, so isUniqueErr can tell them apart.
-- Settings name their key column `name` and notifications their read flag `is_read`: KEY and
-- READ are reserved words.

-- +goose Up
CREATE TABLE students (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  first_name VARCHAR(255) NOT NULL,
  last_name VARCHAR(255) NOT NULL,
  email VARCHAR(255) NOT NULL,
  membership_id VARCHAR(255) NOT NULL DEFAULT '',
  preferred_days VARCHAR(20) NOT NULL DEFAULT '0|1|2|3|4|5|6',
  active TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  cooldown_until DATETIME NULL,
  deleted_at DATETIME NULL,
  invite_next_at DATETIME NULL,
  CONSTRAINT students_email UNIQUE (email)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE instructors (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  first_name VARCHAR(255) NOT NULL,
  last_name VARCHAR(255) NOT NULL,
  email VARCHAR(255) NOT NULL,
  active TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  deleted_at DATETIME NULL,
  CONSTRAINT instructors_email UNIQUE (email)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE timetables (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name VARCHAR(255) NOT NULL,
  status VARCHAR(20) NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'saved')),
  is_default TINYINT(1) NOT NULL DEFAULT 0,
  active TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP())
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE training_sessions (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  date DATE NOT NULL,
  day_of_week TINYINT NOT NULL DEFAULT 0,
  status VARCHAR(20) NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'scheduled', 'invitations_sent', 'completed', 'cancelled')),
  timetable_id BIGINT NULL,
  notes TEXT NULL,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  CONSTRAINT training_sessions_date UNIQUE (date),
  FOREIGN KEY (timetable_id) REFERENCES timetables (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE session_slots (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  session_id BIGINT NOT NULL,
  instructor_id BIGINT NOT NULL,
  removed TINYINT(1) NOT NULL DEFAULT 0,
  CONSTRAINT session_slots_session_instructor UNIQUE (session_id, instructor_id),
  FOREIGN KEY (session_id) REFERENCES training_sessions (id) ON DELETE CASCADE,
  FOREIGN KEY (instructor_id) REFERENCES instructors (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE disciplines (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name VARCHAR(255) NOT NULL,
  abbreviation VARCHAR(255) NOT NULL DEFAULT '',
  active TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  CONSTRAINT disciplines_name UNIQUE (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE timeslots (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  timetable_id BIGINT NOT NULL,
  start_time VARCHAR(8) NOT NULL,
  CONSTRAINT timeslots_timetable_start_time UNIQUE (timetable_id, start_time),
  FOREIGN KEY (timetable_id) REFERENCES timetables (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE groups (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name VARCHAR(255) NOT NULL,
  color VARCHAR(20) NOT NULL DEFAULT '#3b82f6',
  is_default TINYINT(1) NOT NULL DEFAULT 0,
  active TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  new_member_priority VARCHAR(20) NOT NULL DEFAULT 'back',
  reactivated_member_priority VARCHAR(20) NOT NULL DEFAULT 'back',
  cooldown_member_priority VARCHAR(20) NOT NULL DEFAULT 'back',
  CONSTRAINT groups_name UNIQUE (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE invitations (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  session_id BIGINT NOT NULL,
  student_id BIGINT NOT NULL,
  timeslot_id BIGINT NOT NULL,
  slot_id BIGINT NOT NULL,
  token VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  status VARCHAR(20) NOT NULL DEFAULT 'scheduled' CHECK (status IN ('scheduled', 'sending', 'invited', 'email_failed', 'confirmed', 'declined', 'expired', 'invalidated', 'cancelled', 'withdrawn')),
  discipline_id BIGINT NULL,
  group_id BIGINT NULL,
  no_show TINYINT(1) NOT NULL DEFAULT 0,
  invited_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  responded_at DATETIME NULL,
  decision_log MEDIUMTEXT NULL,
  CONSTRAINT invitations_token UNIQUE (token),
  FOREIGN KEY (session_id) REFERENCES training_sessions (id) ON DELETE CASCADE,
  FOREIGN KEY (student_id) REFERENCES students (id) ON DELETE CASCADE,
  FOREIGN KEY (timeslot_id) REFERENCES timeslots (id) ON DELETE CASCADE,
  FOREIGN KEY (slot_id) REFERENCES session_slots (id) ON DELETE CASCADE,
  FOREIGN KEY (discipline_id) REFERENCES disciplines (id) ON DELETE SET NULL,
  FOREIGN KEY (group_id) REFERENCES groups (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE student_preferred_timeslots (
  student_id BIGINT NOT NULL,
  timeslot_id BIGINT NOT NULL,
  timetable_id BIGINT NOT NULL,
  PRIMARY KEY (student_id, timeslot_id),
  FOREIGN KEY (student_id) REFERENCES students (id) ON DELETE CASCADE,
  FOREIGN KEY (timeslot_id) REFERENCES timeslots (id) ON DELETE CASCADE,
  FOREIGN KEY (timetable_id) REFERENCES timetables (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE student_groups (
  student_id BIGINT NOT NULL,
  group_id BIGINT NOT NULL,
  joined_at DATETIME NULL,
  reactivated_at DATETIME NULL,
  PRIMARY KEY (student_id, group_id),
  CONSTRAINT student_groups_student UNIQUE (student_id),
  FOREIGN KEY (student_id) REFERENCES students (id) ON DELETE CASCADE,
  FOREIGN KEY (group_id) REFERENCES groups (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE timetable_groups (
  timetable_id BIGINT NOT NULL,
  group_id BIGINT NOT NULL,
  percentage INT NOT NULL DEFAULT 100,
  position INT NOT NULL DEFAULT 0,
  PRIMARY KEY (timetable_id, group_id),
  FOREIGN KEY (timetable_id) REFERENCES timetables (id) ON DELETE CASCADE,
  FOREIGN KEY (group_id) REFERENCES groups (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE discipline_groups (
  discipline_id BIGINT NOT NULL,
  group_id BIGINT NOT NULL,
  PRIMARY KEY (discipline_id, group_id),
  FOREIGN KEY (discipline_id) REFERENCES disciplines (id) ON DELETE CASCADE,
  FOREIGN KEY (group_id) REFERENCES groups (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE buddy_groups (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP())
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

-- id keeps the order members were added in (SQLite's rowid did that before).
CREATE TABLE buddy_group_members (
  id BIGINT NOT NULL AUTO_INCREMENT,
  buddy_group_id BIGINT NOT NULL,
  student_id BIGINT NOT NULL,
  PRIMARY KEY (buddy_group_id, student_id),
  CONSTRAINT buddy_group_members_id UNIQUE (id),
  CONSTRAINT buddy_group_members_student UNIQUE (student_id),
  FOREIGN KEY (buddy_group_id) REFERENCES buddy_groups (id) ON DELETE CASCADE,
  FOREIGN KEY (student_id) REFERENCES students (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE notifications (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  type VARCHAR(30) NOT NULL CHECK (type IN ('invitation_confirmed', 'invitation_declined', 'invitation_expired', 'invitation_cancelled', 'session_full', 'session_no_longer_full')),
  invitation_id BIGINT NULL,
  session_id BIGINT NULL,
  student_name VARCHAR(511) NOT NULL DEFAULT '',
  session_date DATE NOT NULL,
  timeslot_start_time VARCHAR(8) NULL,
  is_read TINYINT(1) NOT NULL DEFAULT 0,
  created_at DATETIME NOT NULL DEFAULT (UTC_TIMESTAMP()),
  FOREIGN KEY (invitation_id) REFERENCES invitations (id) ON DELETE CASCADE,
  FOREIGN KEY (session_id) REFERENCES training_sessions (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

CREATE TABLE settings (
  name VARCHAR(100) NOT NULL PRIMARY KEY,
  value TEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_as_ci;

INSERT INTO settings (name, value) VALUES
  ('club_name', 'Sports Club'),
  ('club_days', '0|1|2|3|4|5|6'),
  ('invitation_expiry_minutes', '120'),
  ('invitation_check_interval_minutes', '15'),
  ('email_locale', 'en'),
  ('timezone', 'Europe/Amsterdam'),
  ('slot_number_digits', '1');

-- +goose Down
DROP TABLE settings;
DROP TABLE notifications;
DROP TABLE buddy_group_members;
DROP TABLE buddy_groups;
DROP TABLE discipline_groups;
DROP TABLE timetable_groups;
DROP TABLE student_groups;
DROP TABLE student_preferred_timeslots;
DROP TABLE invitations;
DROP TABLE groups;
DROP TABLE timeslots;
DROP TABLE disciplines;
DROP TABLE session_slots;
DROP TABLE training_sessions;
DROP TABLE timetables;
DROP TABLE instructors;
DROP TABLE students;
