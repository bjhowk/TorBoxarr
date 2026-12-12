package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mrjoiny/torboxarr/internal/store"
)

// A worker that loaded the job before the Arr client deleted it must not be
// able to write it back and resume the job.
func TestUpdateJob_StaleCopyCannotOverwriteRemoval(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	job := makeJob("rm-race-001", "pub-rm-race-001", store.StateLocalDownloading)
	if err := st.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	// The worker's copy, loaded before the delete request.
	stale, err := st.GetJobByID(ctx, "rm-race-001")
	if err != nil {
		t.Fatal(err)
	}

	// The API marks the job for removal (as markRemovePending does).
	fresh, err := st.GetJobByID(ctx, "rm-race-001")
	if err != nil {
		t.Fatal(err)
	}
	fresh.DeleteRequested = true
	if err := st.UpdateJobState(ctx, fresh, store.StateRemovePending, "remove requested"); err != nil {
		t.Fatalf("mark remove pending: %v", err)
	}

	// The worker finishes and tries to move the job on.
	stale.UpdatedAt = time.Now().UTC()
	err = st.UpdateJobState(ctx, stale, store.StateLocalVerify, "local download finished")
	if !errors.Is(err, store.ErrRemovalRequested) {
		t.Fatalf("stale write error = %v, want ErrRemovalRequested", err)
	}

	got, err := st.GetJobByID(ctx, "rm-race-001")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.StateRemovePending || !got.DeleteRequested {
		t.Fatalf("state = %q, delete_requested = %v; want remove_pending and true", got.State, got.DeleteRequested)
	}

	// The remover works on a copy that carries the flag and may finish.
	if err := st.UpdateJobState(ctx, got, store.StateRemoved, "local payload removed"); err != nil {
		t.Fatalf("remover write: %v", err)
	}
	final, _ := st.GetJobByID(ctx, "rm-race-001")
	if final.State != store.StateRemoved {
		t.Fatalf("final state = %q, want removed", final.State)
	}
}

func TestIsDeleteRequested(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	if got, err := st.IsDeleteRequested(ctx, "does-not-exist"); err != nil || got {
		t.Fatalf("missing job: got %v, %v; want false, nil", got, err)
	}
	job := makeJob("rm-flag-001", "pub-rm-flag-001", store.StateCompleted)
	if err := st.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.IsDeleteRequested(ctx, "rm-flag-001"); got {
		t.Fatal("new job reports delete requested")
	}
	job.DeleteRequested = true
	if err := st.UpdateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.IsDeleteRequested(ctx, "rm-flag-001"); !got {
		t.Fatal("flag not reported after update")
	}
}
