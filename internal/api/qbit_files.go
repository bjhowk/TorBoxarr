package api

// qBittorrent Web API endpoints that tools such as Cleanuparr need on top of the
// basic add/info/delete set: per-torrent properties, trackers and files, file
// priorities, and the "excluded file names" preference.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/mrjoiny/torboxarr/internal/compat"
	"github.com/mrjoiny/torboxarr/internal/exclude"
	"github.com/mrjoiny/torboxarr/internal/store"
)

// QBitTorrentFile is one entry of /api/v2/torrents/files.
type QBitTorrentFile struct {
	Index        int     `json:"index"`
	Name         string  `json:"name"`
	Size         int64   `json:"size"`
	Progress     float64 `json:"progress"`
	Priority     int     `json:"priority"`
	IsSeed       bool    `json:"is_seed"`
	PieceRange   []int   `json:"piece_range"`
	Availability float64 `json:"availability"`
}

func normalizeHash(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

// qbitJob looks a qBittorrent job up by its hash (the job's public ID), case-insensitively.
func (s *Server) qbitJob(ctx context.Context, hash string) (*store.Job, error) {
	hash = normalizeHash(hash)
	if hash == "" {
		return nil, nil
	}
	job, err := s.store.GetJobByPublicID(ctx, hash)
	if err != nil || job == nil {
		return nil, err
	}
	if job.ClientKind != store.ClientKindQBit || job.State == store.StateRemoved {
		return nil, nil
	}
	return job, nil
}

func (s *Server) handleQBitProperties(w http.ResponseWriter, r *http.Request) {
	job, err := s.qbitJob(r.Context(), r.URL.Query().Get("hash"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if job == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	info := compat.ProjectQBitTorrent(job)
	writeJSON(w, http.StatusOK, map[string]any{
		"hash":                info.Hash,
		"name":                info.Name,
		"save_path":           info.SavePath,
		"content_path":        info.ContentPath,
		"total_size":          info.TotalSize,
		"total_downloaded":    info.Downloaded,
		"addition_date":       info.AddedOn,
		"completion_date":     info.CompletionOn,
		"creation_date":       info.AddedOn,
		"is_private":          false,
		"share_ratio":         0,
		"seeds":               0,
		"seeds_total":         0,
		"peers":               0,
		"peers_total":         0,
		"pieces_have":         0,
		"pieces_num":          0,
		"piece_size":          0,
		"dl_speed":            info.DLSpeed,
		"up_speed":            0,
		"eta":                 info.Eta,
		"time_elapsed":        0,
		"seeding_time":        0,
		"nb_connections":      0,
		"comment":             "TorBox via TorBoxarr",
		"created_by":          "TorBoxarr",
		"total_uploaded":      0,
		"total_wasted":        0,
		"dl_limit":            -1,
		"up_limit":            -1,
		"reannounce":          0,
		"last_seen":           -1,
		"infohash_v1":         info.Hash,
		"infohash_v2":         "",
		"isPrivate":           false,
		"has_metadata":        true,
		"download_path":       "",
		"popularity":          0,
		"total_size_reported": info.TotalSize,
	})
}

// handleQBitTrackers returns no trackers: TorBox handles all swarm traffic, the
// NAS never talks to trackers or peers. Unknown hashes return 404 like qBittorrent.
func (s *Server) handleQBitTrackers(w http.ResponseWriter, r *http.Request) {
	job, err := s.qbitJob(r.Context(), r.URL.Query().Get("hash"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if job == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, []map[string]any{})
}

func (s *Server) handleQBitFiles(w http.ResponseWriter, r *http.Request) {
	job, err := s.qbitJob(r.Context(), r.URL.Query().Get("hash"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if job == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	files, err := s.store.ListJobFiles(r.Context(), job.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	parts, err := s.store.ListTransferParts(r.Context(), job.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	completed := job.State == store.StateCompleted
	out := make([]QBitTorrentFile, 0, len(files))
	for _, f := range files {
		entry := QBitTorrentFile{
			Index:        f.FileIndex,
			Name:         f.Name,
			Size:         f.Size,
			Priority:     f.Priority,
			PieceRange:   []int{0, 0},
			Availability: 1,
		}
		if !f.Skipped() {
			entry.Progress = fileProgress(f, parts, completed)
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, out)
}

func fileProgress(f *store.JobFile, parts []*store.TransferPart, completed bool) float64 {
	if completed {
		return 1
	}
	for _, p := range parts {
		match := p.FileID != nil && f.FileID != nil && *p.FileID == *f.FileID
		if !match && strings.ReplaceAll(p.RelativePath, "\\", "/") != f.Name {
			continue
		}
		if p.Completed {
			return 1
		}
		if p.ContentLength > 0 {
			return float64(p.BytesDone) / float64(p.ContentLength)
		}
		return 0
	}
	return 0
}

// handleQBitFilePrio implements torrents/filePrio. Priority 0 skips a file: it is
// not downloaded, or deleted from staging if it already was. Any other priority
// is stored as normal.
func (s *Server) handleQBitFilePrio(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	job, err := s.qbitJob(r.Context(), r.PostForm.Get("hash"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if job == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	priority, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("priority")))
	if err != nil || priority < 0 || priority > 7 {
		http.Error(w, "invalid priority", http.StatusBadRequest)
		return
	}
	if priority != store.FilePrioritySkip {
		priority = store.FilePriorityNormal
	}
	var indexes []int
	for _, raw := range splitPipe(r.PostForm.Get("id")) {
		idx, err := strconv.Atoi(raw)
		if err != nil || idx < 0 {
			http.Error(w, "invalid file id", http.StatusBadRequest)
			return
		}
		indexes = append(indexes, idx)
	}
	if len(indexes) == 0 {
		http.Error(w, "invalid file id", http.StatusBadRequest)
		return
	}
	updated, err := s.store.SetJobFilePriority(r.Context(), job.ID, indexes, priority)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if updated < int64(len(indexes)) {
		// qBittorrent answers 409 when metadata is missing or an id is unknown.
		http.Error(w, "file ids not found", http.StatusConflict)
		return
	}
	s.log.Info("qbit file priority set", "job_id", job.ID, "public_id", job.PublicID, "files", indexes, "priority", priority)
	w.WriteHeader(http.StatusOK)
}

// handleQBitSetPreferences accepts app/setPreferences. Only the excluded file
// names list is used; everything else is accepted and ignored.
func (s *Server) handleQBitSetPreferences(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var prefs map[string]any
	if err := json.Unmarshal([]byte(r.PostForm.Get("json")), &prefs); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	names, hasNames := prefs["excluded_file_names"]
	enabled, hasEnabled := prefs["excluded_file_names_enabled"]
	if !hasNames && !hasEnabled {
		w.WriteHeader(http.StatusOK)
		return
	}
	value := ""
	if hasNames {
		if str, ok := names.(string); ok {
			value = str
		}
	} else if current, ok, err := s.store.GetConfigValue(r.Context(), exclude.ConfigKey); err == nil && ok {
		value = current
	}
	if on, ok := enabled.(bool); hasEnabled && ok && !on {
		value = ""
	}
	if err := s.store.SetConfigValue(r.Context(), exclude.ConfigKey, value); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("excluded file names updated", "patterns", exclude.Parse(value).Len())
	w.WriteHeader(http.StatusOK)
}

func (s *Server) excludedFileNames(ctx context.Context) string {
	value, ok, err := s.store.GetConfigValue(ctx, exclude.ConfigKey)
	if err != nil || !ok {
		return ""
	}
	return value
}

// handleQBitSpeedLimitsMode reports that alternative speed limits are off.
func (s *Server) handleQBitSpeedLimitsMode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("0"))
}
