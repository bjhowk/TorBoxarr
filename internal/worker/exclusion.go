package worker

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/mrjoiny/torboxarr/internal/exclude"
	"github.com/mrjoiny/torboxarr/internal/store"
	"github.com/mrjoiny/torboxarr/internal/torbox"
)

// excludeMatcher returns the "excluded file names" list set through the
// qBittorrent API (app/setPreferences), e.g. by Cleanuparr's blacklist sync.
func (o *Orchestrator) excludeMatcher(ctx context.Context) *exclude.Matcher {
	raw, ok, err := o.store.GetConfigValue(ctx, exclude.ConfigKey)
	if err != nil {
		o.log.Warn("failed to read excluded file names", "error", err)
		return nil
	}
	if !ok {
		return nil
	}
	return exclude.Parse(raw)
}

// fileSkipper returns a predicate for remote files that must not be downloaded:
// files matching the exclusion list and files set to priority 0 through
// torrents/filePrio (e.g. by Cleanuparr's malware blocker).
func (o *Orchestrator) fileSkipper(ctx context.Context, jobID string) (func(torbox.RemoteFile) bool, error) {
	matcher := o.excludeMatcher(ctx)
	known, err := o.store.ListJobFiles(ctx, jobID)
	if err != nil {
		return nil, err
	}
	skippedIDs := map[string]bool{}
	skippedNames := map[string]bool{}
	for _, f := range known {
		if !f.Skipped() {
			continue
		}
		if f.FileID != nil && *f.FileID != "" {
			skippedIDs[*f.FileID] = true
		}
		skippedNames[f.Name] = true
	}
	return func(f torbox.RemoteFile) bool {
		if f.FileID != "" && skippedIDs[f.FileID] {
			return true
		}
		if skippedNames[remoteFileName(f)] {
			return true
		}
		return matcher.Match(f.RelativePath) || matcher.Match(f.Name)
	}, nil
}

// remoteFileName is the name exposed through torrents/files.
func remoteFileName(f torbox.RemoteFile) string {
	for _, v := range []string{f.Name, f.RelativePath, f.ShortName} {
		if v = strings.TrimSpace(v); v != "" {
			return strings.ReplaceAll(v, "\\", "/")
		}
	}
	return f.FileID
}

// recordJobFiles stores the remote file list so the qBittorrent API can expose it.
func (o *Orchestrator) recordJobFiles(ctx context.Context, jobID string, files []torbox.RemoteFile, skip func(torbox.RemoteFile) bool) error {
	if len(files) == 0 {
		return nil
	}
	now := time.Now().UTC()
	rows := make([]*store.JobFile, 0, len(files))
	for idx, f := range files {
		row := &store.JobFile{
			JobID:     jobID,
			FileIndex: idx,
			Name:      remoteFileName(f),
			Size:      f.Size,
			Priority:  store.FilePriorityNormal,
			UpdatedAt: now,
		}
		if f.FileID != "" {
			id := f.FileID
			row.FileID = &id
		}
		if skip != nil && skip(f) {
			row.Priority = store.FilePrioritySkip
		}
		rows = append(rows, row)
	}
	return o.store.EnsureJobFiles(ctx, rows)
}

// partSkipped reports whether an already registered transfer part has been
// excluded after registration.
func (o *Orchestrator) partSkipped(ctx context.Context, jobID string, part *store.TransferPart) (bool, error) {
	files, err := o.store.ListJobFiles(ctx, jobID)
	if err != nil {
		return false, err
	}
	rel := strings.ReplaceAll(part.RelativePath, "\\", "/")
	for _, f := range files {
		if !f.Skipped() {
			continue
		}
		if part.FileID != nil && f.FileID != nil && *part.FileID == *f.FileID {
			return true, nil
		}
		if f.Name == rel {
			return true, nil
		}
	}
	return o.excludeMatcher(ctx).Match(part.RelativePath), nil
}

// removeSkippedPart deletes the local data and the transfer part of a skipped file.
func (o *Orchestrator) removeSkippedPart(ctx context.Context, job *store.Job, part *store.TransferPart) {
	if part.TempPath != "" {
		if err := os.Remove(part.TempPath); err != nil && !os.IsNotExist(err) {
			o.log.Warn("failed to delete skipped file", "job_id", job.ID, "path", part.TempPath, "error", err)
		}
	}
	if err := o.store.DeleteTransferPart(ctx, job.ID, part.PartKey); err != nil {
		o.log.Warn("failed to delete skipped transfer part", "job_id", job.ID, "part_key", part.PartKey, "error", err)
		return
	}
	o.log.Info("skipped file removed", "job_id", job.ID, "public_id", job.PublicID, "part_key", part.PartKey, "path", part.RelativePath)
}

// dropSkippedParts removes all skipped parts and returns the remaining ones.
func (o *Orchestrator) dropSkippedParts(ctx context.Context, job *store.Job, parts []*store.TransferPart) ([]*store.TransferPart, error) {
	kept := make([]*store.TransferPart, 0, len(parts))
	for _, part := range parts {
		skipped, err := o.partSkipped(ctx, job.ID, part)
		if err != nil {
			return nil, err
		}
		if skipped {
			o.removeSkippedPart(ctx, job, part)
			continue
		}
		kept = append(kept, part)
	}
	return kept, nil
}
