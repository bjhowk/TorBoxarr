package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mrjoiny/torboxarr/internal/exclude"
	"github.com/mrjoiny/torboxarr/internal/store"
)

// addTestTorrent adds one torrent job with two known files and returns its public ID.
func addTestTorrent(t *testing.T, env *testEnv, sid string) (string, *store.Job) {
	t.Helper()
	env.qbitMultipartAdd(t, sid, map[string]string{
		"urls":     "magnet:?xt=urn:btih:aaaa1111bbbb2222cccc3333dddd4444eeee5555&dn=Movie.2024",
		"category": "movies",
	})
	jobs, err := env.store.ListVisibleClientJobs(context.Background(), store.ClientKindQBit, "", 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected one job, got %d (%v)", len(jobs), err)
	}
	job := jobs[0]
	id0, id1 := "0", "1"
	if err := env.store.EnsureJobFiles(context.Background(), []*store.JobFile{
		{JobID: job.ID, FileIndex: 0, FileID: &id0, Name: "Movie.2024/Movie.2024.mkv", Size: 1000, Priority: 1, UpdatedAt: time.Now()},
		{JobID: job.ID, FileIndex: 1, FileID: &id1, Name: "Movie.2024/Movie.2024.exe", Size: 10, Priority: 1, UpdatedAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	return job.PublicID, job
}

func TestQBitInfo_HashFilterIsCaseInsensitive(t *testing.T) {
	env := newTestEnv(t)
	sid := env.loginQBit(t)
	publicID, _ := addTestTorrent(t, env, sid)

	rec := env.qbitRequest(t, "GET", "/api/v2/torrents/info?hashes="+strings.ToUpper(publicID), nil, "", sid)
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["hash"] != publicID {
		t.Fatalf("expected the job for an upper-case hash, got %v", got)
	}
}

func TestQBitPropertiesTrackersFiles(t *testing.T) {
	env := newTestEnv(t)
	sid := env.loginQBit(t)
	publicID, _ := addTestTorrent(t, env, sid)
	upper := strings.ToUpper(publicID)

	rec := env.qbitRequest(t, "GET", "/api/v2/torrents/properties?hash="+upper, nil, "", sid)
	if rec.Code != http.StatusOK {
		t.Fatalf("properties status = %d", rec.Code)
	}
	var props map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &props)
	if props["is_private"] != false {
		t.Errorf("is_private = %v, want false", props["is_private"])
	}

	rec = env.qbitRequest(t, "GET", "/api/v2/torrents/trackers?hash="+upper, nil, "", sid)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("trackers = %d %q, want 200 []", rec.Code, rec.Body.String())
	}

	rec = env.qbitRequest(t, "GET", "/api/v2/torrents/files?hash="+upper, nil, "", sid)
	var files []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[1]["name"] != "Movie.2024/Movie.2024.exe" || files[1]["index"] != float64(1) || files[1]["priority"] != float64(1) {
		t.Fatalf("unexpected files: %v", files)
	}

	for _, path := range []string{"properties", "trackers", "files"} {
		rec = env.qbitRequest(t, "GET", "/api/v2/torrents/"+path+"?hash=ffffffffffffffffffffffffffffffffffffffff", nil, "", sid)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s for unknown hash = %d, want 404", path, rec.Code)
		}
	}
}

func TestQBitFilePrio_SkipsFile(t *testing.T) {
	env := newTestEnv(t)
	sid := env.loginQBit(t)
	publicID, job := addTestTorrent(t, env, sid)

	form := url.Values{"hash": {strings.ToUpper(publicID)}, "id": {"1"}, "priority": {"0"}}
	rec := env.qbitRequest(t, "POST", "/api/v2/torrents/filePrio", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", sid)
	if rec.Code != http.StatusOK {
		t.Fatalf("filePrio status = %d %s", rec.Code, rec.Body.String())
	}
	files, _ := env.store.ListJobFiles(context.Background(), job.ID)
	if files[0].Skipped() || !files[1].Skipped() {
		t.Fatalf("expected only file 1 skipped, got %v / %v", files[0].Priority, files[1].Priority)
	}

	// Unknown index → 409 like qBittorrent.
	form = url.Values{"hash": {publicID}, "id": {"7"}, "priority": {"0"}}
	rec = env.qbitRequest(t, "POST", "/api/v2/torrents/filePrio", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", sid)
	if rec.Code != http.StatusConflict {
		t.Errorf("unknown file id status = %d, want 409", rec.Code)
	}

	// A refreshed file list must not undo the skip.
	id1 := "1"
	_ = env.store.EnsureJobFiles(context.Background(), []*store.JobFile{{JobID: job.ID, FileIndex: 1, FileID: &id1, Name: "Movie.2024/Movie.2024.exe", Size: 10, Priority: 1}})
	files, _ = env.store.ListJobFiles(context.Background(), job.ID)
	if !files[1].Skipped() {
		t.Error("skip was undone by EnsureJobFiles")
	}
}

func TestQBitSetPreferences_ExcludedFileNames(t *testing.T) {
	env := newTestEnv(t)
	sid := env.loginQBit(t)

	prefs, _ := json.Marshal(map[string]any{"excluded_file_names": "*.exe\n*.lnk"})
	form := url.Values{"json": {string(prefs)}}
	rec := env.qbitRequest(t, "POST", "/api/v2/app/setPreferences", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", sid)
	if rec.Code != http.StatusOK {
		t.Fatalf("setPreferences status = %d", rec.Code)
	}
	value, ok, _ := env.store.GetConfigValue(context.Background(), exclude.ConfigKey)
	if !ok || value != "*.exe\n*.lnk" {
		t.Fatalf("stored value = %q (%v)", value, ok)
	}

	rec = env.qbitRequest(t, "GET", "/api/v2/app/preferences", nil, "", sid)
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["excluded_file_names"] != "*.exe\n*.lnk" || got["excluded_file_names_enabled"] != true {
		t.Errorf("preferences = %v", got)
	}

	// Disabling clears the list.
	prefs, _ = json.Marshal(map[string]any{"excluded_file_names_enabled": false})
	form = url.Values{"json": {string(prefs)}}
	env.qbitRequest(t, "POST", "/api/v2/app/setPreferences", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", sid)
	value, _, _ = env.store.GetConfigValue(context.Background(), exclude.ConfigKey)
	if value != "" {
		t.Errorf("expected cleared list, got %q", value)
	}
}

func TestQBitDelete_UpperCaseHash(t *testing.T) {
	env := newTestEnv(t)
	sid := env.loginQBit(t)
	publicID, _ := addTestTorrent(t, env, sid)

	form := url.Values{"hashes": {strings.ToUpper(publicID)}, "deleteFiles": {"true"}}
	rec := env.qbitRequest(t, "POST", "/api/v2/torrents/delete", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", sid)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d", rec.Code)
	}
	job, _ := env.store.GetJobByPublicID(context.Background(), publicID)
	if job.State != store.StateRemovePending {
		t.Errorf("State = %q, want %q", job.State, store.StateRemovePending)
	}
}

func TestQBitSpeedLimitsMode(t *testing.T) {
	env := newTestEnv(t)
	sid := env.loginQBit(t)
	rec := env.qbitRequest(t, "GET", "/api/v2/transfer/speedLimitsMode", nil, "", sid)
	if rec.Code != http.StatusOK || rec.Body.String() != "0" {
		t.Errorf("speedLimitsMode = %d %q", rec.Code, rec.Body.String())
	}
}
