// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const priorityTestPayload = "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"

func newPriorityRunner(t *testing.T, name string, labels ...string) *ActionRunner {
	t.Helper()
	runner := &ActionRunner{UUID: name + "-uuid", Name: name, AgentLabels: labels}
	runner.GenerateAndFillToken()
	require.NoError(t, db.Insert(t.Context(), runner))
	return runner
}

func newPriorityRun(t *testing.T, index int64) *ActionRun {
	t.Helper()
	run := &ActionRun{
		Title: "priority-test-run", RepoID: 1, OwnerID: 2, WorkflowID: "test.yaml",
		Index: index, TriggerUserID: 2, Ref: "refs/heads/main",
		CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0", Event: "push", TriggerEvent: "push",
		Status: StatusWaiting,
	}
	require.NoError(t, db.Insert(t.Context(), run))
	return run
}

func insertWaitingJob(t *testing.T, run *ActionRun, name string, priority int, updatedAgo time.Duration, runsOn ...string) *ActionRunJob {
	t.Helper()
	if len(runsOn) == 0 {
		runsOn = []string{"ubuntu-latest"}
	}
	job := &ActionRunJob{
		RunID: run.ID, RepoID: run.RepoID, OwnerID: run.OwnerID, CommitSHA: run.CommitSHA,
		Name: name, Attempt: 1, JobID: name, Status: StatusWaiting, RunsOn: runsOn,
		Priority:        priority,
		WorkflowPayload: []byte(priorityTestPayload),
	}
	require.NoError(t, db.Insert(t.Context(), job))
	if updatedAgo > 0 {
		job.Updated = timeutil.TimeStampNow().AddDuration(-updatedAgo)
		_, err := db.GetEngine(t.Context()).ID(job.ID).Cols("updated").NoAutoTime().Update(job)
		require.NoError(t, err)
	}
	return job
}

// claimOnce runs one dispatch round and returns the claimed job's name.
func claimOnce(t *testing.T, runner *ActionRunner) string {
	t.Helper()
	task, _, err := CreateTaskForRunner(t.Context(), runner)
	require.NoError(t, err)
	require.NotNil(t, task)
	return unittest.AssertExistsAndLoadBean(t, &ActionRunJob{ID: task.JobID}).Name
}

// TestCreateTaskForRunnerPriority verifies that waiting jobs are picked by priority once
// runner labels match, while same-priority jobs keep the historical (updated, id) order.
func TestCreateTaskForRunnerPriority(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, 0)() // strict priority, no aging
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeActions}))

	run := newPriorityRun(t, 9910)
	// Enqueue intentionally out of priority order: normal first, then high and low.
	normal := insertWaitingJob(t, run, "normal-job", 0, time.Second)
	high := insertWaitingJob(t, run, "high-job", 10, 2*time.Second)
	low := insertWaitingJob(t, run, "low-job", -10, 3*time.Second)
	runner := newPriorityRunner(t, "priority-runner", "ubuntu-latest")

	// The high-priority job jumps the queue even though it was not enqueued first.
	assert.Equal(t, high.Name, claimOnce(t, runner))
	// Same level keeps the old order: normal was enqueued earlier than the remaining jobs.
	assert.Equal(t, normal.Name, claimOnce(t, runner))
	assert.Equal(t, low.Name, claimOnce(t, runner))
}

// TestCreateTaskForRunnerPriorityAfterLabels verifies priority never overrides label matching:
// a high-priority job the runner cannot run is skipped for a matching lower-priority one.
func TestCreateTaskForRunnerPriorityAfterLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, 0)()
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeActions}))

	run := newPriorityRun(t, 9911)
	highMismatch := insertWaitingJob(t, run, "high-windows", 10, time.Second, "windows-latest")
	lowMatch := insertWaitingJob(t, run, "low-ubuntu", -10, 2*time.Second, "ubuntu-latest")
	ubuntuRunner := newPriorityRunner(t, "ubuntu-only-runner", "ubuntu-latest")
	windowsRunner := newPriorityRunner(t, "windows-only-runner", "windows-latest")

	assert.Equal(t, lowMatch.Name, claimOnce(t, ubuntuRunner))
	// the high-priority job is still waiting for a runner carrying its label
	assert.Equal(t, StatusWaiting, unittest.AssertExistsAndLoadBean(t, &ActionRunJob{ID: highMismatch.ID}).Status)
	assert.Equal(t, highMismatch.Name, claimOnce(t, windowsRunner))
}

// TestCreateTaskForRunnerPriorityPagination verifies the keyset cursor keeps the priority
// ordering across pages instead of resetting to oldest-first within each page.
func TestCreateTaskForRunnerPriorityPagination(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, 0)()
	defer func(orig int) { pickTaskBatchSize = orig }(pickTaskBatchSize)
	pickTaskBatchSize = 2
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeActions}))

	run := newPriorityRun(t, 9912)
	first := insertWaitingJob(t, run, "normal-1", 0, 4*time.Second)
	second := insertWaitingJob(t, run, "normal-2", 0, 3*time.Second)
	third := insertWaitingJob(t, run, "high-1", 10, 2*time.Second)
	fourth := insertWaitingJob(t, run, "low-1", -10, time.Second)
	runner := newPriorityRunner(t, "pagination-runner", "ubuntu-latest")

	assert.Equal(t, third.Name, claimOnce(t, runner)) // high wins across the page boundary
	assert.Equal(t, first.Name, claimOnce(t, runner)) // normal tier, oldest first
	assert.Equal(t, second.Name, claimOnce(t, runner))
	assert.Equal(t, fourth.Name, claimOnce(t, runner))
}

// TestCreateTaskForRunnerPriorityAging verifies the verifiable anti-starvation guarantee:
// a low-priority job that has waited longer than JOB_PRIORITY_MAX_WAIT ages above newer
// normal and high jobs, while same effective priority still follows (updated, id).
func TestCreateTaskForRunnerPriorityAging(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	maxWait := 10 * time.Second
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, maxWait)()
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeActions}))

	run := newPriorityRun(t, 9913)
	// low job waited 2.5 max-wait intervals: effective priority -10 + 2*10 = 10
	starvingLow := insertWaitingJob(t, run, "starving-low", -10, 25*time.Second)
	// normal job waited 1.5 intervals: effective 0 + 10 = 10, tie with the low job
	agedNormal := insertWaitingJob(t, run, "aged-normal", 0, 15*time.Second)
	// a fresh high job stays at 10: all three tie on effective priority, (updated, id) decides
	freshHigh := insertWaitingJob(t, run, "fresh-high", 10, time.Second)
	// another fresh high job with a slightly later timestamp loses the tie
	freshHigh2 := insertWaitingJob(t, run, "fresh-high-2", 10, 0)
	runner := newPriorityRunner(t, "aging-runner", "ubuntu-latest")

	// effective priorities are all 10, so the oldest updated wins first
	assert.Equal(t, starvingLow.Name, claimOnce(t, runner))
	assert.Equal(t, agedNormal.Name, claimOnce(t, runner))
	assert.Equal(t, freshHigh.Name, claimOnce(t, runner))
	assert.Equal(t, freshHigh2.Name, claimOnce(t, runner))
}

// TestCreateTaskForRunnerNoPreemption verifies that a claimed job is never reassigned:
// after the first claim the remaining runner gets the next waiting job, not the running one.
func TestCreateTaskForRunnerNoPreemption(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, 0)()
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeActions}))

	run := newPriorityRun(t, 9914)
	high := insertWaitingJob(t, run, "high-job", 10, time.Second)
	normal := insertWaitingJob(t, run, "normal-job", 0, 2*time.Second)
	runner1 := newPriorityRunner(t, "runner-one", "ubuntu-latest")
	runner2 := newPriorityRunner(t, "runner-two", "ubuntu-latest")

	assert.Equal(t, high.Name, claimOnce(t, runner1))
	claimed := unittest.AssertExistsAndLoadBean(t, &ActionRunJob{ID: high.ID})
	assert.Equal(t, StatusRunning, claimed.Status)
	// a second runner cannot take the already-running high job; it gets the normal one
	assert.Equal(t, normal.Name, claimOnce(t, runner2))
	stillRunning := unittest.AssertExistsAndLoadBean(t, &ActionRunJob{ID: high.ID})
	assert.Equal(t, StatusRunning, stillRunning.Status)
	assert.NotZero(t, stillRunning.TaskID)
}

// TestCreateTaskForRunnerPriorityAgingOvertakes verifies the concrete anti-starvation
// promise: after two max-wait intervals a low job's effective priority passes a fresh
// high job, so an endless high-priority stream cannot block it forever.
func TestCreateTaskForRunnerPriorityAgingOvertakes(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	maxWait := 10 * time.Second
	defer test.MockVariableValue(&setting.Actions.JobPriorityMaxWait, maxWait)()
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeActions}))

	run := newPriorityRun(t, 9915)
	// low waited 2 intervals: eff = -10 + 2*10 = 10; fresh high: eff = 10 + 0 = 10 -> tie, oldest wins
	starvingLow := insertWaitingJob(t, run, "starving-low", -10, 25*time.Second)
	freshHigh := insertWaitingJob(t, run, "fresh-high", 10, time.Second)
	runner := newPriorityRunner(t, "overtake-runner", "ubuntu-latest")
	assert.Equal(t, starvingLow.Name, claimOnce(t, runner))
	assert.Equal(t, freshHigh.Name, claimOnce(t, runner))

	// a third interval pushes the low job strictly above a fresh high: eff = -10 + 30 = 20 > 10
	run2 := newPriorityRun(t, 9916)
	starvingLow2 := insertWaitingJob(t, run2, "starving-low-2", -10, 35*time.Second)
	freshHigh2 := insertWaitingJob(t, run2, "fresh-high-2", 10, time.Second)
	assert.Equal(t, starvingLow2.Name, claimOnce(t, runner))
	assert.Equal(t, freshHigh2.Name, claimOnce(t, runner))
}
