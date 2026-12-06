package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const (
	stateSuccess           = "success"
	stateImportedDuplicate = "imported_duplicate"
)

type Email struct {
	MessageID string
	Subject   string
	Sender    string
	Date      string
}

type Attachment struct {
	MessageID    string
	Key          string
	Name         string
	Sender       string
	Subject      string
	Path         string
	SHA256       string
	State        string
	TaskUUID     string
	DocumentID   int64
	DuplicateIDs string
	Error        string
}

type State struct {
	db *sql.DB
}

func lockImporter(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open importer lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another paperless-import process is already running")
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func openState(path string) (*State, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open state database: %w", err)
	}
	db.SetMaxOpenConns(1)
	statements := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA foreign_keys=ON`,
		`CREATE TABLE IF NOT EXISTS emails (
			message_id TEXT PRIMARY KEY, subject TEXT, sender TEXT, message_date TEXT,
			labels_done INTEGER NOT NULL DEFAULT 0, last_error TEXT, updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS attachments (
			message_id TEXT NOT NULL REFERENCES emails(message_id), attachment_key TEXT NOT NULL,
			original_name TEXT NOT NULL, file_path TEXT NOT NULL, sha256 TEXT NOT NULL,
			state TEXT NOT NULL, task_uuid TEXT, document_id INTEGER, duplicate_ids TEXT,
			error TEXT, updated_at TEXT NOT NULL, PRIMARY KEY (message_id, attachment_key)
		)`,
		`CREATE INDEX IF NOT EXISTS attachments_state_idx ON attachments(state)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			return nil, fmt.Errorf("initialize state database: %w", err)
		}
	}
	return &State{db: db}, nil
}

func (s *State) upsertEmail(e Email) error {
	_, err := s.db.Exec(`INSERT INTO emails(message_id,subject,sender,message_date,updated_at)
		VALUES(?,?,?,?,?) ON CONFLICT(message_id) DO UPDATE SET
		subject=COALESCE(excluded.subject,emails.subject),
		sender=COALESCE(excluded.sender,emails.sender),
		message_date=COALESCE(excluded.message_date,emails.message_date),
		last_error=NULL,
		updated_at=excluded.updated_at`, e.MessageID, nullString(e.Subject), nullString(e.Sender), nullString(e.Date), now())
	return err
}

func (s *State) getAttachment(messageID, key string) (Attachment, bool, error) {
	var a Attachment
	var task, dup, note sql.NullString
	var docID sql.NullInt64
	err := s.db.QueryRow(`SELECT message_id,attachment_key,original_name,file_path,sha256,state,
		task_uuid,document_id,duplicate_ids,error FROM attachments WHERE message_id=? AND attachment_key=?`, messageID, key).
		Scan(&a.MessageID, &a.Key, &a.Name, &a.Path, &a.SHA256, &a.State, &task, &docID, &dup, &note)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	a.TaskUUID, a.DuplicateIDs, a.Error = task.String, dup.String, note.String
	a.DocumentID = docID.Int64
	return a, true, nil
}

func (s *State) upsertAttachment(a Attachment) (bool, error) {
	var existing int
	err := s.db.QueryRow(`SELECT 1 FROM attachments WHERE message_id=? AND file_path=? AND sha256=? LIMIT 1`,
		a.MessageID, a.Path, a.SHA256).Scan(&existing)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	_, err = s.db.Exec(`INSERT INTO attachments(message_id,attachment_key,original_name,file_path,sha256,state,updated_at)
		VALUES(?,?,?,?,?,'staged',?) ON CONFLICT(message_id,attachment_key) DO UPDATE SET
		original_name=excluded.original_name,file_path=excluded.file_path,sha256=excluded.sha256,
		state='staged',error=NULL,updated_at=excluded.updated_at`,
		a.MessageID, a.Key, a.Name, a.Path, a.SHA256, now())
	return err == nil, err
}

func (s *State) uploadCandidates(retryRejected bool) ([]Attachment, error) {
	if retryRejected {
		return s.attachmentsByState("staged", "failed")
	}
	return s.attachmentsByState("staged")
}

func (s *State) coalesceAttachment(a Attachment, canonicalKey string) error {
	_, err := s.db.Exec(`UPDATE attachments SET state='coalesced',task_uuid=NULL,document_id=NULL,
		duplicate_ids=NULL,error=? ,updated_at=? WHERE message_id=? AND attachment_key=?`,
		"same staged file is tracked by "+canonicalKey, now(), a.MessageID, a.Key)
	return err
}

func (s *State) setAttachment(a Attachment) error {
	_, err := s.db.Exec(`UPDATE attachments SET state=?,task_uuid=?,document_id=?,duplicate_ids=?,error=?,updated_at=?
		WHERE message_id=? AND attachment_key=?`, a.State, nullString(a.TaskUUID), nullInt(a.DocumentID),
		nullString(a.DuplicateIDs), nullString(a.Error), now(), a.MessageID, a.Key)
	return err
}

func (s *State) attachmentsByState(states ...string) ([]Attachment, error) {
	if len(states) == 0 {
		return nil, nil
	}
	marks := strings.TrimRight(strings.Repeat("?,", len(states)), ",")
	args := make([]any, len(states))
	for i, state := range states {
		args[i] = state
	}
	rows, err := s.db.Query(`SELECT a.message_id,a.attachment_key,a.original_name,a.file_path,a.sha256,a.state,
		COALESCE(a.task_uuid,''),COALESCE(a.document_id,0),COALESCE(a.duplicate_ids,''),COALESCE(a.error,''),
		COALESCE(e.sender,''),COALESCE(e.subject,'')
		FROM attachments AS a JOIN emails AS e ON e.message_id=a.message_id
		WHERE a.state IN (`+marks+`) ORDER BY a.updated_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Attachment
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.MessageID, &a.Key, &a.Name, &a.Path, &a.SHA256, &a.State,
			&a.TaskUUID, &a.DocumentID, &a.DuplicateIDs, &a.Error, &a.Sender, &a.Subject); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func (s *State) attachmentsForEmail(messageID string) ([]Attachment, error) {
	rows, err := s.db.Query(`SELECT message_id,attachment_key,original_name,file_path,sha256,state,
		COALESCE(task_uuid,''),COALESCE(document_id,0),COALESCE(duplicate_ids,''),COALESCE(error,'')
		FROM attachments WHERE message_id=?`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Attachment
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.MessageID, &a.Key, &a.Name, &a.Path, &a.SHA256, &a.State,
			&a.TaskUUID, &a.DocumentID, &a.DuplicateIDs, &a.Error); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func (s *State) staged() ([]Attachment, error) { return s.attachmentsByState("staged") }

func (s *State) unlabeledEmails() ([]string, error) {
	rows, err := s.db.Query(`SELECT message_id FROM emails WHERE labels_done=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *State) emailsWithoutAttachments() ([]Email, error) {
	rows, err := s.db.Query(`SELECT e.message_id,COALESCE(e.subject,''),COALESCE(e.sender,'')
		FROM emails AS e
		WHERE e.labels_done=0 AND e.last_error IS NULL
		AND NOT EXISTS (SELECT 1 FROM attachments AS a WHERE a.message_id=e.message_id)
		ORDER BY e.updated_at,e.message_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var emails []Email
	for rows.Next() {
		var email Email
		if err := rows.Scan(&email.MessageID, &email.Subject, &email.Sender); err != nil {
			return nil, err
		}
		emails = append(emails, email)
	}
	return emails, rows.Err()
}

func (s *State) setLabelsDone(messageID string) error {
	_, err := s.db.Exec(`UPDATE emails SET labels_done=1,last_error=NULL,updated_at=? WHERE message_id=?`, now(), messageID)
	return err
}

func (s *State) setEmailError(messageID, note string) error {
	_, err := s.db.Exec(`UPDATE emails SET last_error=?,updated_at=? WHERE message_id=?`, note, now(), messageID)
	return err
}

func (s *State) hasActiveTasks() (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM attachments WHERE state IN ('uploading','processing') LIMIT 1`).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *State) counts() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT state,COUNT(*) FROM attachments GROUP BY state ORDER BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return nil, err
		}
		counts[state] = count
	}
	return counts, rows.Err()
}

func (s *State) markUnknownUploads() error {
	_, err := s.db.Exec(`UPDATE attachments SET state='uncertain',
		error=COALESCE(error,'Importer stopped before saving the Paperless task UUID; check Paperless before retrying'),
		updated_at=? WHERE state='uploading' AND (task_uuid IS NULL OR task_uuid='')`, now())
	return err
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullInt(value int64) any {
	if value == 0 {
		return nil
	}
	return value
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
