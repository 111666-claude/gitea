// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"sync"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestActionsJobPriorityDispatch verifies end-to-end ordering with two runner labels and
// all three priorities: label qualification is applied first, then priority, then the
// stable (updated, id) order, with controllable queue wait times.
func TestActionsJobPriorityDispatch(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, 0)() // strict priority for deterministic ordering
	ctx := t.Context()

	run := &actions_model.ActionRun{
		Title: "priority-dispatch-run", RepoID: 1, OwnerID: 2, WorkflowID: "test.yaml",
		Index: 9920, TriggerUserID: 2, Ref: "refs/heads/main",
		CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0", Event: "push", TriggerEvent: "push",
		Status: actions_model.StatusWaiting,
	}
	require.NoError(t, db.Insert(ctx, run))

	insert := func(name string, priority int, updatedAgo time.Duration, runsOn ...string) *actions_model.ActionRunJob {
		job := &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: run.RepoID, OwnerID: run.OwnerID, CommitSHA: run.CommitSHA,
			Name: name, Attempt: 1, JobID: name, Status: actions_model.StatusWaiting,
			RunsOn: runsOn, Priority: priority,
			WorkflowPayload: minimalConcurrentWorkflowPayload(name),
		}
		require.NoError(t, db.Insert(ctx, job))
		if updatedAgo > 0 {
			job.Updated = timeutil.TimeStampNow().AddDuration(-updatedAgo)
			_, err := db.GetEngine(ctx).ID(job.ID).Cols("updated").NoAutoTime().Update(job)
			require.NoError(t, err)
		}
		return job
	}

	// Six jobs: three priorities per label, enqueued so timestamps oppose priority order.
	ubuntuLow := insert("ubuntu-low", -10, 6*time.Second, "ubuntu-latest")
	ubuntuNorm := insert("ubuntu-normal", 0, 5*time.Second, "ubuntu-latest")
	ubuntuHigh := insert("ubuntu-high", 10, 4*time.Second, "ubuntu-latest")
	winLow := insert("windows-low", -10, 3*time.Second, "windows-latest")
	winNorm := insert("windows-normal", 0, 2*time.Second, "windows-latest")
	winHigh := insert("windows-high", 10, time.Second, "windows-latest")

	mustRunner := func(name string, labels ...string) *actions_model.ActionRunner {
		r := &actions_model.ActionRunner{UUID: name + "-uuid", Name: name, AgentLabels: labels}
		r.GenerateAndFillToken()
		require.NoError(t, db.Insert(ctx, r))
		return r
	}
	ubuntuRunner := mustRunner("ubuntu-priority-runner", "ubuntu-latest")
	windowsRunner := mustRunner("windows-priority-runner", "windows-latest")

	// Each label class dispatches high -> normal -> low regardless of enqueue time.
	claimName := func(runner *actions_model.ActionRunner) string {
		task, _, err := actions_model.CreateTaskForRunner(ctx, runner)
		require.NoError(t, err)
		require.NotNil(t, task)
		return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: task.JobID}).Name
	}
	assert.Equal(t, ubuntuHigh.Name, claimName(ubuntuRunner))
	assert.Equal(t, winHigh.Name, claimName(windowsRunner))
	assert.Equal(t, ubuntuNorm.Name, claimName(ubuntuRunner))
	assert.Equal(t, winNorm.Name, claimName(windowsRunner))
	assert.Equal(t, ubuntuLow.Name, claimName(ubuntuRunner))
	assert.Equal(t, winLow.Name, claimName(windowsRunner))
}

// TestActionsJobPriorityConcurrentClaim verifies concurrent claim uniqueness when jobs
// carry different priorities: every runner claims a distinct job and none is claimed twice.
func TestActionsJobPriorityConcurrentClaim(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, 0)()
	ctx := t.Context()

	run := &actions_model.ActionRun{
		Title: "priority-concurrent-run", RepoID: 1, OwnerID: 2, WorkflowID: "test.yaml",
		Index: 9921, TriggerUserID: 2, Ref: "refs/heads/main",
		CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0", Event: "push", TriggerEvent: "push",
		Status: actions_model.StatusWaiting,
	}
	require.NoError(t, db.Insert(ctx, run))

	const numJobs = 6
	priorities := []int{10, 0, -10, 10, 0, -10}
	jobs := make([]*actions_model.ActionRunJob, numJobs)
	for i := range numJobs {
		jobID := "priority-concurrent-job-" + string(rune('a'+i))
		jobs[i] = &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: run.RepoID, OwnerID: run.OwnerID, CommitSHA: run.CommitSHA,
			Name: jobID, Attempt: 1, JobID: jobID, Status: actions_model.StatusWaiting,
			RunsOn: []string{"ubuntu-latest"}, Priority: priorities[i],
			WorkflowPayload: minimalConcurrentWorkflowPayload(jobID),
		}
		require.NoError(t, db.Insert(ctx, jobs[i]))
	}

	runners := make([]*actions_model.ActionRunner, numJobs)
	for i := range numJobs {
		r := &actions_model.ActionRunner{
			UUID:        "priority-concurrent-runner-" + string(rune('a'+i)),
			Name:        "priority-concurrent-runner-" + string(rune('a'+i)),
			AgentLabels: []string{"ubuntu-latest"},
		}
		r.GenerateAndFillToken()
		runners[i] = r
		require.NoError(t, db.Insert(ctx, runners[i]))
	}

	type result struct {
		task *actions_model.ActionTask
		err  error
	}
	results := make([]result, numJobs)
	var wg sync.WaitGroup
	for i := range numJobs {
		wg.Go(func() {
			results[i].task, _, results[i].err = actions_model.CreateTaskForRunner(ctx, runners[i])
		})
	}
	wg.Wait()

	claimedJobIDs := make(map[int64]bool)
	for i, r := range results {
		require.NoError(t, r.err, "runner %d got an unexpected error", i)
		require.NotNil(t, r.task, "runner %d did not get a task even though free jobs exist", i)
		assert.False(t, claimedJobIDs[r.task.JobID], "job %d was claimed by more than one runner", r.task.JobID)
		claimedJobIDs[r.task.JobID] = true
	}
	assert.Len(t, claimedJobIDs, numJobs)
}
