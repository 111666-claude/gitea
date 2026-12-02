// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import (
	"time"
)

// ActionTask represents a ActionTask
type ActionTask struct {
	// ID is the unique identifier for the action task
	ID int64 `json:"id"`
	// Name is the name of the workflow
	Name string `json:"name"`
	// HeadBranch is the branch that triggered the workflow
	HeadBranch string `json:"head_branch"`
	// HeadSHA is the commit SHA that triggered the workflow
	HeadSHA string `json:"head_sha"`
	// RunNumber is the sequential number of the workflow run
	RunNumber int64 `json:"run_number"`
	// Event is the type of event that triggered the workflow
	Event string `json:"event"`
	// DisplayTitle is the display title for the workflow run
	DisplayTitle string `json:"display_title"`
	// Status indicates the current status of the workflow run
	Status string `json:"status"`
	// WorkflowID is the identifier of the workflow
	WorkflowID string `json:"workflow_id"`
	// URL is the API URL for this workflow run
	URL string `json:"url"`
	// swagger:strfmt date-time
	CreatedAt time.Time `json:"created_at"`
	// swagger:strfmt date-time
	UpdatedAt time.Time `json:"updated_at"`
	// swagger:strfmt date-time
	RunStartedAt time.Time `json:"run_started_at"`
}

// ActionTaskResponse returns a ActionTask
type ActionTaskResponse struct {
	// Entries contains the list of workflow runs
	Entries []*ActionTask `json:"workflow_runs"`
	// TotalCount is the total number of workflow runs
	TotalCount int64 `json:"total_count"`
}

// CreateActionWorkflowDispatch represents the payload for triggering a workflow dispatch event
// swagger:model
type CreateActionWorkflowDispatch struct {
	// required: true
	// example: refs/heads/main
	Ref string `json:"ref" binding:"Required"`
	// required: false
	Inputs map[string]string `json:"inputs,omitempty"`
}

// ActionWorkflow represents a ActionWorkflow
type ActionWorkflow struct {
	// ID is the unique identifier for the workflow
	ID string `json:"id"`
	// Name is the name of the workflow
	Name string `json:"name"`
	// Path is the file path of the workflow
	Path string `json:"path"`
	// State indicates if the workflow is active or disabled
	State string `json:"state"`
	// swagger:strfmt date-time
	CreatedAt time.Time `json:"created_at"`
	// swagger:strfmt date-time
	UpdatedAt time.Time `json:"updated_at"`
	// URL is the API URL for this workflow
	URL string `json:"url"`
	// HTMLURL is the web URL for viewing the workflow
	HTMLURL string `json:"html_url"`
	// BadgeURL is the URL for the workflow badge
	BadgeURL string `json:"badge_url"`
	// swagger:strfmt date-time
	DeletedAt time.Time `json:"deleted_at"`
}

// ActionWorkflowResponse returns a ActionWorkflow
type ActionWorkflowResponse struct {
	Workflows  []*ActionWorkflow `json:"workflows"`
	TotalCount int64             `json:"total_count"`
}

// ActionWorkflowPreflight is the read-only result of resolving a workflow's reusable
// workflow call graph at one pinned commit. It never creates runs, jobs or status checks.
// swagger:model
type ActionWorkflowPreflight struct {
	// SHA is the resolved full commit SHA the entry workflow was read from.
	SHA string `json:"sha"`
	// Workflow is the repository-relative path of the entry workflow.
	Workflow string `json:"workflow"`
	// Status is "ok" when no error-severity diagnostics were found, otherwise "invalid".
	Status string `json:"status"`
	// Truncated is true when a bounded graph or diagnostic limit was reached.
	Truncated bool `json:"truncated"`
	// Counts summarizes the report.
	Counts ActionWorkflowPreflightCounts `json:"counts"`
	// Limits are the bounds applied while resolving the graph.
	Limits ActionWorkflowPreflightLimits `json:"limits"`
	// Nodes are the workflow files reachable from the entry workflow.
	Nodes []*ActionWorkflowPreflightNode `json:"nodes"`
	// Edges are the reusable `uses:` calls between nodes.
	Edges []*ActionWorkflowPreflightEdge `json:"edges"`
	// Diagnostics is the bounded list of findings, each with its call chain.
	Diagnostics []*ActionWorkflowPreflightDiagnostic `json:"diagnostics"`
}

// ActionWorkflowPreflightCounts holds report totals.
type ActionWorkflowPreflightCounts struct {
	Nodes       int `json:"nodes"`
	Edges       int `json:"edges"`
	Diagnostics int `json:"diagnostics"`
	Errors      int `json:"errors"`
	Warnings    int `json:"warnings"`
}

// ActionWorkflowPreflightLimits are the safety bounds of the preflight walk.
type ActionWorkflowPreflightLimits struct {
	// MaxDepth is the maximum number of workflow files in one call chain, including the entry.
	MaxDepth int `json:"max_depth"`
	// MaxNodes is the maximum number of distinct workflow files resolved.
	MaxNodes int `json:"max_nodes"`
	// MaxDiagnostics is the maximum number of diagnostics returned.
	MaxDiagnostics int `json:"max_diagnostics"`
}

// ActionWorkflowPreflightNode is one workflow file in the resolved call graph.
type ActionWorkflowPreflightNode struct {
	// ID is the stable node key: "<repoID>@<commitSHA>:<path>".
	ID string `json:"id"`
	// Owner is the repository owner (user or organization).
	Owner string `json:"owner"`
	// Repo is the repository name.
	Repo string `json:"repo"`
	// Path is the repository-relative workflow file path.
	Path string `json:"path"`
	// CommitSHA is the pinned commit the file content was read from.
	CommitSHA string `json:"commit_sha"`
	// IsRoot marks the workflow requested by the API caller.
	IsRoot bool `json:"is_root"`
	// WorkflowCall is the reusable contract declared by this file, when it declares workflow_call.
	WorkflowCall *ActionWorkflowCallContract `json:"workflow_call,omitempty"`
}

// ActionWorkflowCallContract summarizes the on.workflow_call declaration of a node.
type ActionWorkflowCallContract struct {
	Inputs  []ActionWorkflowCallInput  `json:"inputs"`
	Secrets []ActionWorkflowCallSecret `json:"secrets"`
	Outputs []ActionWorkflowCallOutput `json:"outputs"`
}

// ActionWorkflowCallInput describes one declared workflow_call input.
type ActionWorkflowCallInput struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
}

// ActionWorkflowCallSecret describes one declared workflow_call secret.
type ActionWorkflowCallSecret struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

// ActionWorkflowCallOutput describes one declared workflow_call output.
type ActionWorkflowCallOutput struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ActionWorkflowPreflightEdge is one reusable `uses:` call site.
type ActionWorkflowPreflightEdge struct {
	// ID is the stable edge key "<fromNodeID>#<jobID>".
	ID string `json:"id"`
	// From is the node ID of the file containing the call.
	From string `json:"from"`
	// To is the node ID of the resolved callee, empty when the reference could not be resolved.
	To string `json:"to,omitempty"`
	// JobID is the caller job identifier.
	JobID string `json:"job_id"`
	// File is the caller file path (same as the From node path, provided for convenience).
	File string `json:"file"`
	// Line is the 1-based line of the `uses:` key.
	Line int `json:"line"`
	// Column is the 1-based column of the `uses:` key.
	Column int `json:"column,omitempty"`
	// Uses is the raw `uses:` value as written.
	Uses string `json:"uses"`
	// ResolvedSHA is the pinned commit SHA of the resolved callee, when available.
	ResolvedSHA string `json:"resolved_sha,omitempty"`
}

// ActionWorkflowPreflightDiagnostic is one bounded preflight finding.
type ActionWorkflowPreflightDiagnostic struct {
	// Code is the stable machine-readable finding code.
	Code string `json:"code"`
	// Severity is "error" or "warning".
	Severity string `json:"severity"`
	// Message is the human-readable finding, matching the corresponding run-time error where possible.
	Message string `json:"message"`
	// File is the repository-relative path of the file the finding points at.
	File string `json:"file,omitempty"`
	// Line is the 1-based line the finding points at, 0 when unknown.
	Line int `json:"line,omitempty"`
	// Column is the 1-based column the finding points at, 0 when unknown.
	Column int `json:"column,omitempty"`
	// JobID is the workflow job associated with the finding, when applicable.
	JobID string `json:"job_id,omitempty"`
	// Chain is the ordered call chain from the entry workflow to the finding's call site.
	Chain []*ActionWorkflowPreflightFrame `json:"chain,omitempty"`
}

// ActionWorkflowPreflightFrame is one frame of a diagnostic's call chain.
type ActionWorkflowPreflightFrame struct {
	Owner     string `json:"owner,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Path      string `json:"path"`
	CommitSHA string `json:"commit_sha,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	Line      int    `json:"line,omitempty"`
	Uses      string `json:"uses,omitempty"`
}

// ActionArtifact represents a ActionArtifact
type ActionArtifact struct {
	ID                 int64              `json:"id"`
	Name               string             `json:"name"`
	SizeInBytes        int64              `json:"size_in_bytes"`
	URL                string             `json:"url"`
	ArchiveDownloadURL string             `json:"archive_download_url"`
	Expired            bool               `json:"expired"`
	WorkflowRun        *ActionWorkflowRun `json:"workflow_run"`

	// swagger:strfmt date-time
	CreatedAt time.Time `json:"created_at"`
	// swagger:strfmt date-time
	UpdatedAt time.Time `json:"updated_at"`
	// swagger:strfmt date-time
	ExpiresAt time.Time `json:"expires_at"`
}

// ActionWorkflowRun represents a WorkflowRun
type ActionWorkflowRun struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
	// PreviousAttemptURL is the API URL of the previous attempt of this run, e.g. ".../actions/runs/{run_id}/attempts/{attempt-1}".
	// It is set only when the current attempt is > 1 (i.e. a rerun). For the first attempt, or for legacy runs that pre-date ActionRunAttempt, it is null.
	PreviousAttemptURL *string `json:"previous_attempt_url"`
	HTMLURL            string  `json:"html_url"`
	JobsURL            string  `json:"jobs_url"`
	LogsURL            string  `json:"logs_url"`
	ArtifactsURL       string  `json:"artifacts_url"`
	CancelURL          string  `json:"cancel_url"`
	RerunURL           string  `json:"rerun_url"`
	DisplayTitle       string  `json:"display_title"`
	Path               string  `json:"path"`
	Event              string  `json:"event"`
	// RunAttempt is 1-based for runs created after ActionRunAttempt was introduced.
	// A value of 0 is a legacy-only sentinel for runs created before attempts existed
	// and indicates no corresponding /attempts/{n} resource is available.
	RunAttempt     int64                 `json:"run_attempt"`
	RunNumber      int64                 `json:"run_number"`
	RepositoryID   int64                 `json:"repository_id,omitempty"`
	HeadSha        string                `json:"head_sha"`
	HeadBranch     string                `json:"head_branch,omitempty"`
	Status         string                `json:"status"`
	Actor          *User                 `json:"actor,omitempty"`
	TriggerActor   *User                 `json:"trigger_actor,omitempty"`
	Repository     *Repository           `json:"repository,omitempty"`
	HeadRepository *Repository           `json:"head_repository,omitempty"`
	Conclusion     string                `json:"conclusion,omitempty"`
	PullRequests   []*PullRequestMinimal `json:"pull_requests"`
	// swagger:strfmt date-time
	CreatedAt time.Time `json:"created_at"`
	// swagger:strfmt date-time
	UpdatedAt time.Time `json:"updated_at"`
	// swagger:strfmt date-time
	StartedAt time.Time `json:"started_at"`
	// swagger:strfmt date-time
	CompletedAt time.Time `json:"completed_at"`
}

// PullRequestMinimal is the minimal information about a pull request, as
// returned in the `pull_requests` field of a workflow run.
type PullRequestMinimal struct {
	ID     int64                  `json:"id"`
	Number int64                  `json:"number"`
	URL    string                 `json:"url"`
	Head   PullRequestMinimalHead `json:"head"`
	Base   PullRequestMinimalHead `json:"base"`
}

// PullRequestMinimalHead is a minimal description of one side of a pull request.
type PullRequestMinimalHead struct {
	Ref  string                     `json:"ref"`
	SHA  string                     `json:"sha"`
	Repo PullRequestMinimalHeadRepo `json:"repo"`
}

// PullRequestMinimalHeadRepo is a minimal description of the repository on one side of a pull request.
type PullRequestMinimalHeadRepo struct {
	ID   int64  `json:"id"`
	URL  string `json:"url"`
	Name string `json:"name"`
}

// ActionWorkflowRunsResponse returns ActionWorkflowRuns
type ActionWorkflowRunsResponse struct {
	Entries    []*ActionWorkflowRun `json:"workflow_runs"`
	TotalCount int64                `json:"total_count"`
}

// ActionWorkflowJobsResponse returns ActionWorkflowJobs
type ActionWorkflowJobsResponse struct {
	Entries    []*ActionWorkflowJob `json:"jobs"`
	TotalCount int64                `json:"total_count"`
}

// ActionArtifactsResponse returns ActionArtifacts
type ActionArtifactsResponse struct {
	Entries    []*ActionArtifact `json:"artifacts"`
	TotalCount int64             `json:"total_count"`
}

// ActionWorkflowStep represents a step of a WorkflowJob
type ActionWorkflowStep struct {
	Name       string `json:"name"`
	Number     int64  `json:"number"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	// swagger:strfmt date-time
	StartedAt time.Time `json:"started_at"`
	// swagger:strfmt date-time
	CompletedAt time.Time `json:"completed_at"`
}

// ActionWorkflowJob represents a WorkflowJob
type ActionWorkflowJob struct {
	ID         int64                 `json:"id"`
	URL        string                `json:"url"`
	HTMLURL    string                `json:"html_url"`
	RunID      int64                 `json:"run_id"`
	RunURL     string                `json:"run_url"`
	Name       string                `json:"name"`
	Labels     []string              `json:"labels"`
	RunAttempt int64                 `json:"run_attempt"`
	HeadSha    string                `json:"head_sha"`
	HeadBranch string                `json:"head_branch,omitempty"`
	Status     string                `json:"status"`
	Conclusion string                `json:"conclusion,omitempty"`
	RunnerID   int64                 `json:"runner_id,omitempty"`
	RunnerName string                `json:"runner_name,omitempty"`
	Steps      []*ActionWorkflowStep `json:"steps"`
	// swagger:strfmt date-time
	CreatedAt time.Time `json:"created_at"`
	// swagger:strfmt date-time
	StartedAt time.Time `json:"started_at"`
	// swagger:strfmt date-time
	CompletedAt time.Time `json:"completed_at"`
}

// ActionRunnerLabel represents a Runner Label
type ActionRunnerLabel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// ActionRunner represents a Runner
type ActionRunner struct {
	ID        int64                `json:"id"`
	Name      string               `json:"name"`
	Status    string               `json:"status"`
	Busy      bool                 `json:"busy"`
	Disabled  bool                 `json:"disabled"`
	Ephemeral bool                 `json:"ephemeral"`
	Labels    []*ActionRunnerLabel `json:"labels"`
}

// EditActionRunnerOption represents the editable fields for a runner.
// swagger:model
type EditActionRunnerOption struct {
	// required: true
	Disabled *bool `json:"disabled"`
}

// ActionRunnersResponse returns Runners
type ActionRunnersResponse struct {
	Entries    []*ActionRunner `json:"runners"`
	TotalCount int64           `json:"total_count"`
}

// RunDetails returns workflow_dispatch runid and url
type RunDetails struct {
	WorkflowRunID int64  `json:"workflow_run_id"`
	RunURL        string `json:"run_url"`
	HTMLURL       string `json:"html_url"`
}
