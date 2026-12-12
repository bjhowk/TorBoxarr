package worker_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mrjoiny/torboxarr/internal/files"
	"github.com/mrjoiny/torboxarr/internal/store"
	"github.com/mrjoiny/torboxarr/internal/worker"
)

// A part recorded as completed whose file is gone used to bounce between
// local_downloading and local_verify forever. It must be downloaded again.
func TestFinalize_MissingPartIsDownloadedAgain(t *testing.T) {
	env := newWorkerEnv(t)
	ctx := context.Background()

	const content = "payload after re-download"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(content))
	}))
	defer server.Close()

	staging := filepath.Join(env.tmpDir, "staging", "loop-001")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	job := makeWorkerJob("loop-001", "pub-loop-001", store.StateLocalVerify, store.SourceTypeTorrent)
	job.RemoteID = strPtr("remote-loop-001")
	job.StagingPath = &staging
	past := time.Now().UTC().Add(-time.Minute)
	job.NextRunAt = &past
	if err := env.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	part := &store.TransferPart{
		JobID:         job.ID,
		PartKey:       "file-1",
		SourceURL:     server.URL + "/file.bin",
		TempPath:      filepath.Join(staging, "file.bin"), // does not exist
		RelativePath:  "file.bin",
		ContentLength: int64(len(content)),
		BytesDone:     int64(len(content)),
		Completed:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := env.store.UpsertTransferPart(ctx, part); err != nil {
		t.Fatal(err)
	}

	cfg := workerConfig(env.tmpDir)
	cfg.Workers.DownloadInterval = 50 * time.Millisecond
	cfg.Workers.FinalizeInterval = 50 * time.Millisecond
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	orch := worker.NewOrchestrator(cfg, logger, env.store, env.layout, files.NewRangeDownloader(logger, 30*time.Second), env.mock)

	startCtx, cancel := context.WithCancel(ctx)
	if err := orch.Start(startCtx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job loop-001 reaches StateCompleted", 5*time.Second, func() bool {
		got, _ := env.store.GetJobByID(ctx, "loop-001")
		return got != nil && got.State == store.StateCompleted
	})
	cancel()
	orch.Wait()

	got, _ := env.store.GetJobByID(ctx, "loop-001")
	data, err := os.ReadFile(filepath.Join(*got.CompletedPath, "file.bin"))
	if err != nil {
		t.Fatalf("completed file: %v", err)
	}
	if string(data) != content {
		t.Fatalf("content = %q, want %q", data, content)
	}
}

// Deleting a job while it is downloading must stop the transfer and end in
// StateRemoved with the local files gone, not resume the job.
func TestDeleteDuringDownload_StopsAndRemoves(t *testing.T) {
	env := newWorkerEnv(t)
	ctx := context.Background()

	// A slow server: the transfer is still running when the delete arrives.
	const size = 1 << 20
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", size))
		w.WriteHeader(http.StatusOK)
		chunk := make([]byte, 4096)
		for sent := 0; sent < size; sent += len(chunk) {
			if sent == 0 {
				close(started)
			}
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}))
	defer server.Close()

	staging := filepath.Join(env.tmpDir, "staging", "del-001")
	job := makeWorkerJob("del-001", "pub-del-001", store.StateLocalDownloadPending, store.SourceTypeTorrent)
	job.RemoteID = strPtr("remote-del-001")
	job.StagingPath = &staging
	past := time.Now().UTC().Add(-time.Minute)
	job.NextRunAt = &past
	if err := env.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := env.store.UpsertTransferPart(ctx, &store.TransferPart{
		JobID: job.ID, PartKey: "file-1", SourceURL: server.URL + "/big.bin",
		TempPath: filepath.Join(staging, "big.bin"), RelativePath: "big.bin",
		ContentLength: size, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := workerConfig(env.tmpDir)
	cfg.Workers.DownloadInterval = 50 * time.Millisecond
	cfg.Workers.RemoveInterval = 50 * time.Millisecond
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	orch := worker.NewOrchestrator(cfg, logger, env.store, env.layout, files.NewRangeDownloader(logger, 30*time.Second), env.mock)
	startCtx, cancel := context.WithCancel(ctx)
	if err := orch.Start(startCtx); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	// What markRemovePending does when Radarr or Cleanuparr deletes the torrent.
	fresh, _ := env.store.GetJobByID(ctx, "del-001")
	fresh.DeleteRequested = true
	if err := env.store.UpdateJobState(ctx, fresh, store.StateRemovePending, "remove requested via Arr-compatible API"); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "job del-001 reaches StateRemoved", 10*time.Second, func() bool {
		got, _ := env.store.GetJobByID(ctx, "del-001")
		return got != nil && got.State == store.StateRemoved
	})
	// Keep the workers running past the end of the transfer: the old code let
	// the downloader write its stale copy back here and resume the job.
	time.Sleep(3 * time.Second)
	cancel()
	orch.Wait()

	got, _ := env.store.GetJobByID(ctx, "del-001")
	if got.State != store.StateRemoved || !got.DeleteRequested {
		t.Fatalf("state = %q, delete_requested = %v after workers stopped", got.State, got.DeleteRequested)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Errorf("staging dir still present: %v", err)
	}
}
