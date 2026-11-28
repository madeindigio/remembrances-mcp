package indexer

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

func otherOrgPrincipal() *principal.Principal {
	return &principal.Principal{
		Org:        "org:globex",
		User:       "app_user:bob",
		WriteScope: "mem_scope:bob",
	}
}

// idleJobManager has no workers, so submitted jobs stay pending in memory.
func idleJobManager(t *testing.T) (*JobManager, *scopedStorage) {
	t.Helper()
	st := newScopedStorage()
	jm := NewJobManager(st, nil, DefaultIndexerConfig(), JobManagerConfig{MaxConcurrentJobs: 0, QueueSize: 10})
	t.Cleanup(jm.Stop)
	return jm, st
}

// TestJobsAreVisibleToTheirOrgOnly: code_index_status lists and reads jobs
// from the in-memory map, which holds every org's jobs. Another org's job
// must be absent from the list and answer like an id that never existed.
func TestJobsAreVisibleToTheirOrgOnly(t *testing.T) {
	requirePrincipalOn(t)
	jm, _ := idleJobManager(t)
	alice := principal.NewContext(context.Background(), testPrincipal())
	bob := principal.NewContext(context.Background(), otherOrgPrincipal())

	aliceJob, err := jm.SubmitJob(alice, t.TempDir(), "alice")
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	bobJob, err := jm.SubmitJob(bob, t.TempDir(), "bob")
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}

	listed := jm.ListActiveJobs(alice)
	if len(listed) != 1 || listed[0].ID != aliceJob.ID {
		t.Errorf("org a lists %+v, want only its own job", listed)
	}
	if got := jm.ListActiveJobs(context.Background()); len(got) != 0 {
		t.Errorf("a caller with no principal lists %d jobs", len(got))
	}

	if _, err := jm.GetJobStatus(alice, aliceJob.ID); err != nil {
		t.Errorf("org a cannot read its own job: %v", err)
	}
	_, foreign := jm.GetJobStatus(alice, bobJob.ID)
	_, missing := jm.GetJobStatus(alice, "job_never")
	if foreign == nil {
		t.Fatal("org a read org b's job")
	}
	if strings.Replace(foreign.Error(), bobJob.ID, "ID", 1) != strings.Replace(missing.Error(), "job_never", "ID", 1) {
		t.Errorf("a foreign job answers %q, a missing one %q", foreign, missing)
	}
}

// TestGetJobStatusCopiesUnderTheLock runs a reader against a worker-style
// writer; under -race the old read-after-unlock is reported.
func TestGetJobStatusCopiesUnderTheLock(t *testing.T) {
	jm, _ := idleJobManager(t)
	withCodeToolsRoots(t, os.TempDir())
	ctx := principal.NewContext(context.Background(), testPrincipal())
	job, err := jm.SubmitJob(ctx, t.TempDir(), "alice")
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			jm.mu.Lock()
			jm.jobs[job.ID].Status = treesitter.IndexingStatusInProgress
			jm.jobs[job.ID].FilesIndexed = i
			jm.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if _, err := jm.GetJobStatus(ctx, job.ID); err != nil {
				t.Errorf("GetJobStatus: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}

// TestAJobRunsWithItsSubmittersProvenance: a job submitted over HTTP from
// another machine with the legacy principal must not become "local" on the
// worker, where there is no request, and must carry no request headers.
func TestAJobRunsWithItsSubmittersProvenance(t *testing.T) {
	allowed, inside, outside, _, _ := rootsFixture(t)
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(false)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })
	withCodeToolsRoots(t, allowed)

	jm, _ := idleJobManager(t)
	remote := requestinfo.NewContext(
		principal.NewContext(context.Background(), storage.LocalPrincipal()),
		&requestinfo.Info{RemoteAddr: "203.0.113.4:5000", Host: "memory.example", Header: http.Header{"Authorization": {"Bearer t"}}})
	job, err := jm.SubmitJob(remote, inside, "p")
	if err != nil {
		t.Fatalf("SubmitJob inside the roots: %v", err)
	}

	jm.mu.RLock()
	stored := jm.jobs[job.ID]
	jm.mu.RUnlock()
	run := jm.jobContext(stored)
	if err := CheckCodeToolsRoot(run, outside); !errors.Is(err, ErrProjectRootNotAllowed) {
		t.Errorf("the worker judged a remote submission as local: %v", err)
	}
	if info, ok := requestinfo.FromContext(run); !ok || info.Header != nil {
		t.Errorf("the job context lost the provenance or kept headers: %+v", info)
	}

	// A local submission stays local on the worker.
	local, err := jm.SubmitJob(principal.NewContext(context.Background(), storage.LocalPrincipal()), outside, "q")
	if err != nil {
		t.Fatalf("a local submission was refused: %v", err)
	}
	jm.mu.RLock()
	stored = jm.jobs[local.ID]
	jm.mu.RUnlock()
	if err := CheckCodeToolsRoot(jm.jobContext(stored), outside); err != nil {
		t.Errorf("a local submission was confined on the worker: %v", err)
	}
}
