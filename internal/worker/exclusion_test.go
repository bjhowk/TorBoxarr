package worker_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrjoiny/torboxarr/internal/exclude"
	"github.com/mrjoiny/torboxarr/internal/files"
	"github.com/mrjoiny/torboxarr/internal/store"
	"github.com/mrjoiny/torboxarr/internal/torbox"
	"github.com/mrjoiny/torboxarr/internal/worker"
)

func startDownloadOrchestrator(t *testing.T, env *workerEnv) (*worker.Orchestrator, context.CancelFunc) {
	t.Helper()
	cfg := workerConfig(env.tmpDir)
	cfg.Workers.DownloadInterval = 100 * time.Millisecond
	cfg.Workers.FinalizeInterval = time.Hour
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	downloader := files.NewRangeDownloader(logger, 30*time.Second)
	orch := worker.NewOrchestrator(cfg, logger, env.store, env.layout, downloader, env.mock)
	ctx, cancel := context.WithCancel(context.Background())
	if err := orch.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return orch, cancel
}

func TestProcessDownloadJob_SkipsExcludedFiles(t *testing.T) {
	env := newWorkerEnv(t)
	ctx := context.Background()

	var exeRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".exe") {
			exeRequests.Add(1)
		}
		const body = "payload"
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	if err := env.store.SetConfigValue(ctx, exclude.ConfigKey, "*.exe\n*.lnk"); err != nil {
		t.Fatal(err)
	}
	env.mock.GetDownloadLinksFn = func(ctx context.Context, sourceType, remoteID string) ([]torbox.DownloadAsset, error) {
		return []torbox.DownloadAsset{
			{FileID: "0", URL: server.URL + "/movie.mkv", RelativePath: "Movie/movie.mkv", Size: 7},
			{FileID: "1", URL: server.URL + "/setup.exe", RelativePath: "Movie/setup.exe", Size: 7},
		}, nil
	}

	job := makeWorkerJob("exclude-001", "pub-exclude-001", store.StateLocalDownloadPending, store.SourceTypeTorrent)
	job.RemoteID = strPtr("remote-exclude-001")
	past := time.Now().UTC().Add(-time.Minute)
	job.NextRunAt = &past
	if err := env.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	orch, cancel := startDownloadOrchestrator(t, env)
	waitFor(t, "job exclude-001 reaches StateLocalVerify", 5*time.Second, func() bool {
		got, _ := env.store.GetJobByID(ctx, "exclude-001")
		return got != nil && got.State == store.StateLocalVerify
	})
	cancel()
	orch.Wait()

	parts, _ := env.store.ListTransferParts(ctx, "exclude-001")
	if len(parts) != 1 || parts[0].RelativePath != "Movie/movie.mkv" {
		t.Fatalf("expected only the mkv part, got %d parts", len(parts))
	}
	if n := exeRequests.Load(); n != 0 {
		t.Fatalf("excluded file was requested %d times", n)
	}
	jobFiles, _ := env.store.ListJobFiles(ctx, "exclude-001")
	if len(jobFiles) != 2 || jobFiles[0].Skipped() || !jobFiles[1].Skipped() {
		t.Fatalf("job files not recorded as expected: %+v", jobFiles)
	}
}

func TestProcessDownloadJob_FailsWhenAllFilesExcluded(t *testing.T) {
	env := newWorkerEnv(t)
	ctx := context.Background()

	if err := env.store.SetConfigValue(ctx, exclude.ConfigKey, "*.exe"); err != nil {
		t.Fatal(err)
	}
	env.mock.GetDownloadLinksFn = func(ctx context.Context, sourceType, remoteID string) ([]torbox.DownloadAsset, error) {
		return []torbox.DownloadAsset{
			{FileID: "0", URL: "http://127.0.0.1:1/Show.S01E01.mkv.exe", RelativePath: "Show.S01E01.mkv.exe", Size: 7},
		}, nil
	}

	job := makeWorkerJob("exclude-002", "pub-exclude-002", store.StateLocalDownloadPending, store.SourceTypeTorrent)
	job.RemoteID = strPtr("remote-exclude-002")
	past := time.Now().UTC().Add(-time.Minute)
	job.NextRunAt = &past
	if err := env.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	orch, cancel := startDownloadOrchestrator(t, env)
	waitFor(t, "job exclude-002 fails", 5*time.Second, func() bool {
		got, _ := env.store.GetJobByID(ctx, "exclude-002")
		return got != nil && got.State == store.StateFailed
	})
	cancel()
	orch.Wait()

	got, _ := env.store.GetJobByID(ctx, "exclude-002")
	if got.ErrorMessage == nil || !strings.Contains(*got.ErrorMessage, "excluded") {
		t.Fatalf("unexpected error message: %v", got.ErrorMessage)
	}
}

func TestProcessDownloadJob_RemovesPartSkippedLater(t *testing.T) {
	env := newWorkerEnv(t)
	ctx := context.Background()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const body = "payload"
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	env.mock.GetDownloadLinksFn = func(ctx context.Context, sourceType, remoteID string) ([]torbox.DownloadAsset, error) {
		return []torbox.DownloadAsset{
			{FileID: "0", URL: server.URL + "/a.mkv", RelativePath: "a.mkv", Size: 7},
			{FileID: "1", URL: server.URL + "/b.scr", RelativePath: "b.scr", Size: 7},
		}, nil
	}
	job := makeWorkerJob("exclude-003", "pub-exclude-003", store.StateLocalDownloadPending, store.SourceTypeTorrent)
	job.RemoteID = strPtr("remote-exclude-003")
	past := time.Now().UTC().Add(-time.Minute)
	job.NextRunAt = &past
	if err := env.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	// Malware blocker marks file 1 as skipped before the downloader runs.
	id0, id1 := "0", "1"
	_ = env.store.EnsureJobFiles(ctx, []*store.JobFile{
		{JobID: "exclude-003", FileIndex: 0, FileID: &id0, Name: "a.mkv", Size: 7, Priority: 1},
		{JobID: "exclude-003", FileIndex: 1, FileID: &id1, Name: "b.scr", Size: 7, Priority: 0},
	})

	orch, cancel := startDownloadOrchestrator(t, env)
	waitFor(t, "job exclude-003 reaches StateLocalVerify", 5*time.Second, func() bool {
		got, _ := env.store.GetJobByID(ctx, "exclude-003")
		return got != nil && got.State == store.StateLocalVerify
	})
	cancel()
	orch.Wait()

	parts, _ := env.store.ListTransferParts(ctx, "exclude-003")
	if len(parts) != 1 || parts[0].RelativePath != "a.mkv" {
		t.Fatalf("expected only a.mkv, got %d parts", len(parts))
	}
}
