package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// File priorities as used by the qBittorrent Web API.
const (
	FilePrioritySkip   = 0
	FilePriorityNormal = 1
)

// JobFile is one file of a remote task, as reported by TorBox.
type JobFile struct {
	JobID     string
	FileIndex int
	FileID    *string
	Name      string
	Size      int64
	Priority  int
	UpdatedAt time.Time
}

// Skipped reports whether the file must not be downloaded.
func (f *JobFile) Skipped() bool {
	return f.Priority == FilePrioritySkip
}

// EnsureJobFiles records the file list of a job. Files that are already known keep
// their priority, so a skip decision survives later refreshes of the list.
func (s *Store) EnsureJobFiles(ctx context.Context, files []*JobFile) error {
	for _, f := range files {
		updated := f.UpdatedAt
		if updated.IsZero() {
			updated = time.Now().UTC()
		}
		_, err := s.execWrite(ctx, `
            INSERT INTO job_files (job_id, file_index, file_id, name, size, priority, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(job_id, file_index) DO UPDATE SET
                file_id = excluded.file_id,
                name = excluded.name,
                size = excluded.size,
                priority = MIN(job_files.priority, excluded.priority),
                updated_at = excluded.updated_at
        `,
			f.JobID,
			f.FileIndex,
			nullableString(f.FileID),
			f.Name,
			f.Size,
			f.Priority,
			formatTime(updated),
		)
		if err != nil {
			return fmt.Errorf("ensure job file: %w", err)
		}
	}
	return nil
}

// ListJobFiles returns the known files of a job ordered by index.
func (s *Store) ListJobFiles(ctx context.Context, jobID string) ([]*JobFile, error) {
	rows, err := s.db.QueryContext(ctx, `
        SELECT job_id, file_index, file_id, name, size, priority, updated_at
        FROM job_files WHERE job_id = ? ORDER BY file_index ASC`, jobID)
	if err != nil {
		return nil, fmt.Errorf("list job files: %w", err)
	}
	defer rows.Close()

	var out []*JobFile
	for rows.Next() {
		var (
			f         JobFile
			fileID    sql.NullString
			updatedAt string
		)
		if err := rows.Scan(&f.JobID, &f.FileIndex, &fileID, &f.Name, &f.Size, &f.Priority, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan job file: %w", err)
		}
		f.FileID = fromNullString(fileID)
		u, err := parseTime(updatedAt)
		if err != nil {
			return nil, err
		}
		f.UpdatedAt = u
		out = append(out, &f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate job files: %w", err)
	}
	return out, nil
}

// SetJobFilePriority sets the priority of the given file indexes. It returns the
// number of files that exist and were updated.
func (s *Store) SetJobFilePriority(ctx context.Context, jobID string, indexes []int, priority int) (int64, error) {
	var total int64
	for _, idx := range indexes {
		result, err := s.execWrite(ctx, `
            UPDATE job_files SET priority = ?, updated_at = ?
            WHERE job_id = ? AND file_index = ?`,
			priority, formatTime(time.Now().UTC()), jobID, idx)
		if err != nil {
			return total, fmt.Errorf("set job file priority: %w", err)
		}
		affected, _ := result.RowsAffected()
		total += affected
	}
	return total, nil
}

// DeleteTransferPart removes a single transfer part of a job.
func (s *Store) DeleteTransferPart(ctx context.Context, jobID, partKey string) error {
	_, err := s.execWrite(ctx, `DELETE FROM transfer_parts WHERE job_id = ? AND part_key = ?`, jobID, partKey)
	if err != nil {
		return fmt.Errorf("delete transfer part: %w", err)
	}
	return nil
}

// GetConfigValue reads a value from config_store. ok is false when the key is unset.
func (s *Store) GetConfigValue(ctx context.Context, key string) (value string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT value FROM config_store WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get config value: %w", err)
	}
	return value, true, nil
}

// SetConfigValue writes a value to config_store.
func (s *Store) SetConfigValue(ctx context.Context, key, value string) error {
	_, err := s.execWrite(ctx, `
        INSERT INTO config_store (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, formatTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("set config value: %w", err)
	}
	return nil
}
