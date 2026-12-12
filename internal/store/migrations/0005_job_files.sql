-- +goose Up
-- Per-job file list as reported by TorBox, with a qBittorrent-style priority.
-- priority 0 = skip (do not download), 1 = normal. file_index is the stable
-- position in TorBox's file list and is what the qBittorrent API exposes.
CREATE TABLE IF NOT EXISTS job_files (
    job_id TEXT NOT NULL,
    file_index INTEGER NOT NULL,
    file_id TEXT,
    name TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    priority INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (job_id, file_index),
    FOREIGN KEY(job_id) REFERENCES jobs(id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE IF EXISTS job_files;
