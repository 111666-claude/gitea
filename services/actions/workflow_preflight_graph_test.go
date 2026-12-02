// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"gitea.dev/actionslib/pkg/model"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRootSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// fakePreflightLoader serves in-memory workflow files keyed by the coordinate the engine asks for.
type fakePreflightLoader struct {
	files  map[string]*preflightSource
	denied map[string]bool
}

func newFakePreflightLoader() *fakePreflightLoader {
	return &fakePreflightLoader{files: map[string]*preflightSource{}, denied: map[string]bool{}}
}

func (f *fakePreflightLoader) addLocal(owner, repo, sha, path, content string) *preflightSource {
	s := &preflightSource{repoID: 1, ownerName: owner, repoName: repo, path: path, commitSHA: sha, content: []byte(content)}
	f.files["local:"+sha+":"+path] = s
	return s
}

func (f *fakePreflightLoader) deniedRepo(coord string) {
	f.denied[coord] = true
}

func (f *fakePreflightLoader) LoadPreflightWorkflow(_ context.Context, caller *preflightSource, ref *model.ReusableWorkflowUses) (*preflightSource, error) {
	if ref.IsLocal() {
		key := "local:" + caller.commitSHA + ":" + ref.Path
		if s, ok := f.files[key]; ok {
			return s, nil
		}
		return nil, fmt.Errorf("fake loader: missing local workflow %s", ref.Path)
	}
	coord := ref.Owner + "/" + ref.Repo
	if f.denied[coord] {
		return nil, &preflightUnreadableError{owner: ref.Owner, repo: ref.Repo}
	}
	key := "remote:" + coord + "@" + ref.Ref + ":" + ref.Path
	if s, ok := f.files[key]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("fake loader: missing remote workflow %s", key)
}

func preflightRoot(owner, repo, path, content string) *preflightSource {
	return &preflightSource{repoID: 1, ownerName: owner, repoName: repo, path: path, commitSHA: testRootSHA, content: []byte(content)}
}

func preflightDiagCodes(report *api.ActionWorkflowPreflight) []string {
	codes := make([]string, 0, len(report.Diagnostics))
	for _, d := range report.Diagnostics {
		codes = append(codes, d.Code)
	}
	return codes
}

func preflightDiagsByCode(report *api.ActionWorkflowPreflight, code string) []*api.ActionWorkflowPreflightDiagnostic {
	var out []*api.ActionWorkflowPreflightDiagnostic
	for _, d := range report.Diagnostics {
		if d.Code == code {
			out = append(out, d)
		}
	}
	return out
}

func lineContaining(content, substr string) int {
	for i, line := range strings.Split(content, "\n") {
		if strings.Contains(line, substr) {
			return i + 1
		}
	}
	return 0
}

// lineOfJobUses returns the 1-based line of the `uses:` key inside the named job.
func lineOfJobUses(content, jobID string) int {
	lines := strings.Split(content, "\n")
	inJob := false
	for i, line := range lines {
		if strings.HasPrefix(line, "  "+jobID+":") {
			inJob = true
			continue
		}
		if inJob && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") {
			inJob = false
		}
		if inJob && strings.Contains(line, "uses:") {
			return i + 1
		}
	}
	return 0
}

const twoLevelCallerYAML = `name: Caller
on: workflow_dispatch
jobs:
  call_mid:
    uses: ./.gitea/workflows/mid.yml
    with:
      msg: hello
    secrets:
      MID_TOKEN: ${{ secrets.ROOT_TOKEN }}
`

const twoLevelMidYAML = `name: Mid
on:
  workflow_call:
    inputs:
      msg:
        type: string
    secrets:
      MID_TOKEN:
        required: true
jobs:
  forward:
    uses: ./.gitea/workflows/leaf.yml
    with:
      msg: ${{ inputs.msg }}
    secrets:
      LEAF_TOKEN: ${{ secrets.MID_TOKEN }}
`

const twoLevelLeafYAML = `name: Leaf
on:
  workflow_call:
    inputs:
      msg:
        type: string
    secrets:
      LEAF_TOKEN:
        required: true
    outputs:
      answer:
        value: ${{ jobs.leaf_job.outputs.result }}
jobs:
  leaf_job:
    runs-on: ubuntu-latest
    outputs:
      result: ${{ steps.gen.outputs.out }}
    steps:
      - id: gen
        run: echo "out=ok" >> "$GITHUB_OUTPUT"
`

func TestPreflightTwoLevelCallGraph(t *testing.T) {
	loader := newFakePreflightLoader()
	root := preflightRoot("alice", "app", ".gitea/workflows/caller.yml", twoLevelCallerYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/mid.yml", twoLevelMidYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/leaf.yml", twoLevelLeafYAML)

	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())

	assert.Equal(t, "ok", report.Status, "diagnostics: %+v", report.Diagnostics)
	assert.Empty(t, report.Diagnostics)
	assert.Len(t, report.Nodes, 3)
	assert.Len(t, report.Edges, 2)

	foundRoot := false
	for _, n := range report.Nodes {
		if n.Path == ".gitea/workflows/caller.yml" {
			assert.True(t, n.IsRoot)
			foundRoot = true
		} else {
			assert.False(t, n.IsRoot)
		}
		assert.Equal(t, testRootSHA, n.CommitSHA)
	}
	assert.True(t, foundRoot)

	edgeJobs := map[string]*api.ActionWorkflowPreflightEdge{}
	for _, e := range report.Edges {
		assert.Positive(t, e.Line)
		edgeJobs[e.JobID] = e
	}
	// Both call sites are recorded with their own caller file.
	require.Contains(t, edgeJobs, "call_mid")
	assert.Equal(t, ".gitea/workflows/caller.yml", edgeJobs["call_mid"].File)
	assert.Contains(t, edgeJobs["call_mid"].To, ".gitea/workflows/mid.yml")
	require.Contains(t, edgeJobs, "forward")
	assert.Equal(t, ".gitea/workflows/mid.yml", edgeJobs["forward"].File)
	assert.Contains(t, edgeJobs["forward"].To, ".gitea/workflows/leaf.yml")

	var leafNode *api.ActionWorkflowPreflightNode
	for _, n := range report.Nodes {
		if n.Path == ".gitea/workflows/leaf.yml" {
			leafNode = n
		}
	}
	require.NotNil(t, leafNode)
	require.NotNil(t, leafNode.WorkflowCall)
	require.Len(t, leafNode.WorkflowCall.Outputs, 1)
	assert.Equal(t, "answer", leafNode.WorkflowCall.Outputs[0].Name)
}

const badOutputsCallerYAML = `name: BadOutputsCaller
on: workflow_dispatch
jobs:
  user:
    needs: [call_bad]
    runs-on: ubuntu-latest
    steps:
      - run: echo ${{ needs.call_bad.outputs.nope }}
  call_bad:
    uses: ./.gitea/workflows/bad-output-lib.yml
`

const badOutputsLibYAML = `name: BadOutputLib
on:
  workflow_call:
    outputs:
      broken:
        value: ${{ jobs.ghost.outputs.missing }}
      also_bad:
        value: ${{ jobs.real_job.outputs.never_declared }}
jobs:
  real_job:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`

func TestPreflightBadOutputs(t *testing.T) {
	loader := newFakePreflightLoader()
	root := preflightRoot("alice", "app", ".gitea/workflows/bad-caller.yml", badOutputsCallerYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/bad-output-lib.yml", badOutputsLibYAML)

	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())

	assert.Equal(t, "invalid", report.Status)
	assert.Contains(t, preflightDiagCodes(report), preflightCodeOutputReferenceInvalid)
	assert.Contains(t, preflightDiagCodes(report), preflightCodeOutputNotDeclared)

	outputRefDiags := preflightDiagsByCode(report, preflightCodeOutputReferenceInvalid)
	require.Len(t, outputRefDiags, 2, "one for the unknown job, one for the undeclared job output")
	for _, d := range outputRefDiags {
		assert.Equal(t, ".gitea/workflows/bad-output-lib.yml", d.File)
		assert.Positive(t, d.Line, "output reference should carry a line")
		require.Len(t, d.Chain, 1)
		assert.Equal(t, "call_bad", d.Chain[0].JobID)
		assert.Equal(t, ".gitea/workflows/bad-caller.yml", d.Chain[0].Path)
	}

	callerOutputDiags := preflightDiagsByCode(report, preflightCodeOutputNotDeclared)
	require.Len(t, callerOutputDiags, 1)
	assert.Equal(t, ".gitea/workflows/bad-caller.yml", callerOutputDiags[0].File)
	assert.Positive(t, callerOutputDiags[0].Line)
}

const missingSecretCallerYAML = `name: MissingSecretCaller
on: workflow_dispatch
jobs:
  call_lib:
    uses: ./.gitea/workflows/secret-lib.yml
    secrets:
      OTHER: ${{ secrets.EXTRA }}
      REQUIRED_ONE: plain-text-not-an-expression
  call_missing:
    uses: ./.gitea/workflows/secret-lib.yml
`

const secretLibYAML = `name: SecretLib
on:
  workflow_call:
    secrets:
      REQUIRED_ONE:
        required: true
      OPTIONAL_ONE:
jobs:
  lib_job:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`

func TestPreflightMissingSecret(t *testing.T) {
	loader := newFakePreflightLoader()
	root := preflightRoot("alice", "app", ".gitea/workflows/secret-caller.yml", missingSecretCallerYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/secret-lib.yml", secretLibYAML)

	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())

	assert.Equal(t, "invalid", report.Status)
	required := preflightDiagsByCode(report, preflightCodeSecretRequiredMissing)
	require.Len(t, required, 1)
	assert.Contains(t, required[0].Message, "REQUIRED_ONE")
	assert.Equal(t, lineOfJobUses(missingSecretCallerYAML, "call_missing"), required[0].Line)
	require.Len(t, required[0].Chain, 1)
	assert.Equal(t, "call_missing", required[0].Chain[0].JobID)

	undeclared := preflightDiagsByCode(report, preflightCodeSecretUndeclared)
	require.Len(t, undeclared, 1)
	assert.Contains(t, undeclared[0].Message, "OTHER")
	assert.Equal(t, lineContaining(missingSecretCallerYAML, "OTHER:"), undeclared[0].Line)
	assert.Equal(t, "call_lib", undeclared[0].JobID)

	invalidValue := preflightDiagsByCode(report, preflightCodeSecretValueInvalid)
	require.Len(t, invalidValue, 1)
	assert.Equal(t, lineContaining(missingSecretCallerYAML, "REQUIRED_ONE: plain-text"), invalidValue[0].Line)
	assert.Equal(t, "call_lib", invalidValue[0].JobID)
}

const cycleRootYAML = `name: CycleRoot
on: workflow_dispatch
jobs:
  call_a:
    uses: ./.gitea/workflows/cycle-a.yml
`

const cycleAYAML = `name: CycleA
on: workflow_call
jobs:
  to_b:
    uses: ./.gitea/workflows/cycle-b.yml
`

const cycleBYAML = `name: CycleB
on: workflow_call
jobs:
  to_a:
    uses: ./.gitea/workflows/cycle-a.yml
`

func TestPreflightCycle(t *testing.T) {
	loader := newFakePreflightLoader()
	root := preflightRoot("alice", "app", ".gitea/workflows/cycle-root.yml", cycleRootYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/cycle-a.yml", cycleAYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/cycle-b.yml", cycleBYAML)

	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())

	assert.Equal(t, "invalid", report.Status)
	cycles := preflightDiagsByCode(report, preflightCodeCycle)
	require.Len(t, cycles, 1, "the cycle must be reported once, not loop forever")
	d := cycles[0]
	require.Len(t, d.Chain, 3, "chain: root->a->b->closing a")
	assert.Equal(t, "call_a", d.Chain[0].JobID)
	assert.Equal(t, "to_b", d.Chain[1].JobID)
	assert.Equal(t, "to_a", d.Chain[2].JobID)
	assert.Equal(t, ".gitea/workflows/cycle-b.yml", d.File)
	assert.Len(t, report.Nodes, 3, "cyclic node is not re-expanded")
}

const selfCycleYAML = `name: SelfCycle
on: workflow_dispatch
jobs:
  call_self:
    uses: ./.gitea/workflows/self-cycle.yml
`

func TestPreflightSelfCycle(t *testing.T) {
	loader := newFakePreflightLoader()
	root := preflightRoot("alice", "app", ".gitea/workflows/self-cycle.yml", selfCycleYAML)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/self-cycle.yml", selfCycleYAML)

	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())
	assert.Contains(t, preflightDiagCodes(report), preflightCodeCycle)
}

func TestPreflightUnreadableCrossRepo(t *testing.T) {
	loader := newFakePreflightLoader()
	rootYAML := `name: Cross
on: workflow_dispatch
jobs:
  cross:
    uses: bob/private-lib/.gitea/workflows/lib.yml@main
`
	root := preflightRoot("alice", "app", ".gitea/workflows/cross-caller.yml", rootYAML)
	loader.deniedRepo("bob/private-lib")

	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())
	assert.Equal(t, "invalid", report.Status)
	unreadable := preflightDiagsByCode(report, preflightCodeReferenceUnreadable)
	require.Len(t, unreadable, 1)
	assert.Contains(t, unreadable[0].Message, "bob/private-lib")
	assert.Equal(t, lineContaining(rootYAML, "uses:"), unreadable[0].Line)
	require.Len(t, unreadable[0].Chain, 1)
	assert.Equal(t, "cross", unreadable[0].Chain[0].JobID)

	require.Len(t, report.Edges, 1)
	assert.Empty(t, report.Edges[0].To)
	assert.Len(t, report.Nodes, 1)
}

func TestPreflightDepthBound(t *testing.T) {
	loader := newFakePreflightLoader()
	// Chain root -> f1 -> f2 -> f3 -> f4; MaxDepth 3 allows root/f1/f2, f2's call exceeds it.
	for i := 1; i <= 4; i++ {
		var jobs string
		if i < 4 {
			jobs = fmt.Sprintf("jobs:\n  to_next:\n    uses: ./.gitea/workflows/f%d.yml\n", i+1)
		} else {
			jobs = "jobs:\n  done:\n    runs-on: ubuntu-latest\n    steps: [{run: echo}]\n"
		}
		content := fmt.Sprintf("name: F%d\non: workflow_call\n%s", i, jobs)
		loader.addLocal("alice", "app", testRootSHA, fmt.Sprintf(".gitea/workflows/f%d.yml", i), content)
	}
	rootContent := "name: Root\non: workflow_dispatch\njobs:\n  call_f1:\n    uses: ./.gitea/workflows/f1.yml\n"
	root := preflightRoot("alice", "app", ".gitea/workflows/root.yml", rootContent)

	report := analyzePreflightGraph(context.Background(), root, loader, PreflightOptions{MaxDepth: 3, MaxNodes: 64, MaxDiagnostics: 100})
	assert.Contains(t, preflightDiagCodes(report), preflightCodeCallDepthExceeded)
}

func TestPreflightNodeBound(t *testing.T) {
	loader := newFakePreflightLoader()
	var rootJobs strings.Builder
	rootJobs.WriteString("name: Root\non: workflow_dispatch\njobs:\n")
	for i := range 10 {
		path := fmt.Sprintf(".gitea/workflows/leaf-%d.yml", i)
		loader.addLocal("alice", "app", testRootSHA, path, "on: workflow_call\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps: [{run: echo}]\n")
		fmt.Fprintf(&rootJobs, "  call_%d:\n    uses: ./%s\n", i, path)
	}
	root := preflightRoot("alice", "app", ".gitea/workflows/root.yml", rootJobs.String())

	report := analyzePreflightGraph(context.Background(), root, loader, PreflightOptions{MaxDepth: 10, MaxNodes: 4, MaxDiagnostics: 100})
	assert.True(t, report.Truncated)
	assert.Contains(t, preflightDiagCodes(report), preflightCodeGraphNodeLimit)
}

func TestPreflightRejectsPathTraversal(t *testing.T) {
	_, err := ResolveUses(context.Background(), "./.gitea/workflows/../../etc/passwd.yml")
	require.Error(t, err)

	_, err = ResolveUses(context.Background(), "../evil.yml")
	require.Error(t, err)

	ref, err := ResolveUses(context.Background(), "./.gitea/workflows/ok.yml")
	require.NoError(t, err)
	assert.True(t, ref.IsLocal())
}

func TestPreflightDeterministic(t *testing.T) {
	run := func() []byte {
		loader := newFakePreflightLoader()
		root := preflightRoot("alice", "app", ".gitea/workflows/caller.yml", twoLevelCallerYAML)
		loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/mid.yml", twoLevelMidYAML)
		loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/leaf.yml", twoLevelLeafYAML)
		report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())
		b, err := json.Marshal(report)
		require.NoError(t, err)
		return b
	}
	first := run()
	second := run()
	assert.JSONEq(t, string(first), string(second))
}

func TestPreflightRequiredInputMissing(t *testing.T) {
	loader := newFakePreflightLoader()
	root := preflightRoot("alice", "app", ".gitea/workflows/input-caller.yml", `name: InputCaller
on: workflow_dispatch
jobs:
  call_lib:
    uses: ./.gitea/workflows/input-lib.yml
    with:
      other: x
`)
	loader.addLocal("alice", "app", testRootSHA, ".gitea/workflows/input-lib.yml", `on:
  workflow_call:
    inputs:
      required_one:
        type: string
        required: true
      typed:
        type: boolean
jobs:
  j:
    runs-on: ubuntu-latest
    steps: [{run: echo}]
`)
	report := analyzePreflightGraph(context.Background(), root, loader, DefaultPreflightOptions())
	assert.Len(t, preflightDiagsByCode(report, preflightCodeInputRequiredMissing), 1)
	assert.Len(t, preflightDiagsByCode(report, preflightCodeInputUndeclared), 1)
}
