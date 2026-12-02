// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gitea.dev/actionslib/pkg/model"
	"gitea.dev/modules/actions/jobparser"
	api "gitea.dev/modules/structs"

	"go.yaml.in/yaml/v4"
)

// Bounds keep the preflight walk finite: a crafted workflow must never drive unbounded
// recursion, fan-out or diagnostic growth. The depth bound matches actionslib's call-chain
// limit (the root workflow counts as level 1).
const (
	preflightMaxDepth       = model.MaxWorkflowCallDepth
	preflightMaxNodes       = 64
	preflightMaxDiagnostics = 100
)

const (
	preflightSeverityError   = "error"
	preflightSeverityWarning = "warning"

	preflightStatusOK      = "ok"
	preflightStatusInvalid = "invalid"
)

// Stable diagnostic codes; callers (and the acceptance checks) key on these.
const (
	preflightCodeWorkflowParseError        = "workflow_parse_error"
	preflightCodeWorkflowInvalid           = "workflow_invalid"
	preflightCodeWorkflowCallConfigInvalid = "workflow_call_config_invalid"
	preflightCodeUsesInvalid               = "uses_invalid"
	preflightCodeReferenceUnresolved       = "reference_unresolved"
	preflightCodeReferenceUnreadable       = "reference_unreadable"
	preflightCodeNotReusable               = "not_reusable"
	preflightCodeCallDepthExceeded         = "call_depth_exceeded"
	preflightCodeCycle                     = "cycle"
	preflightCodeGraphNodeLimit            = "graph_node_limit"
	preflightCodeWithInvalid               = "with_invalid"
	preflightCodeInputRequiredMissing      = "input_required_missing"
	preflightCodeInputTypeMismatch         = "input_type_mismatch"
	preflightCodeInputUndeclared           = "input_undeclared"
	preflightCodeSecretRequiredMissing     = "secret_required_missing"
	preflightCodeSecretUndeclared          = "secret_undeclared"
	preflightCodeSecretValueInvalid        = "secret_value_invalid"
	preflightCodeOutputReferenceInvalid    = "output_reference_invalid"
	preflightCodeOutputNotDeclared         = "output_not_declared"
)

// PreflightOptions configures the bounded graph walk. Zero values fall back to the defaults.
type PreflightOptions struct {
	MaxDepth       int
	MaxNodes       int
	MaxDiagnostics int
}

func DefaultPreflightOptions() PreflightOptions {
	return PreflightOptions{
		MaxDepth:       preflightMaxDepth,
		MaxNodes:       preflightMaxNodes,
		MaxDiagnostics: preflightMaxDiagnostics,
	}
}

func (o PreflightOptions) withDefaults() PreflightOptions {
	d := DefaultPreflightOptions()
	if o.MaxDepth > 0 {
		d.MaxDepth = o.MaxDepth
	}
	if o.MaxNodes > 0 {
		d.MaxNodes = o.MaxNodes
	}
	if o.MaxDiagnostics > 0 {
		d.MaxDiagnostics = o.MaxDiagnostics
	}
	return d
}

// preflightLoader resolves a `uses:` reference to its workflow source, enforcing the
// caller's read permissions and pinning every ref to a commit SHA.
type preflightLoader interface {
	LoadPreflightWorkflow(ctx context.Context, caller *preflightSource, ref *model.ReusableWorkflowUses) (*preflightSource, error)
}

// preflightUnreadableError mirrors the run-time distinction that a missing and an
// unreadable cross-repo workflow are reported with the same message, so private repo
// existence is not disclosed.
type preflightUnreadableError struct {
	owner string
	repo  string
}

func (e *preflightUnreadableError) Error() string {
	return fmt.Sprintf("reusable workflow repository %s/%s does not exist or is not readable", e.owner, e.repo)
}

// preflightJobPos keeps the source positions of one job's call-related nodes.
type preflightJobPos struct {
	id         string
	keyNode    *yaml.Node
	node       *yaml.Node
	usesKey    *yaml.Node
	usesVal    *yaml.Node
	withKey    *yaml.Node
	withNode   *yaml.Node
	secretKey  *yaml.Node
	secretNode *yaml.Node
}

// preflightDoc is the position index of one workflow document.
type preflightDoc struct {
	root        *yaml.Node
	jobs        []*preflightJobPos // jobs in document order
	jobByID     map[string]*preflightJobPos
	callOutputs map[string]*yaml.Node // workflow_call output name -> its mapping node
}

func parsePreflightDoc(content []byte) (*preflightDoc, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return nil, errors.New("empty workflow document")
		}
		root = root.Content[0]
	}
	d := &preflightDoc{root: root, jobByID: map[string]*preflightJobPos{}, callOutputs: map[string]*yaml.Node{}}
	if root.Kind != yaml.MappingNode {
		return d, nil
	}
	jobsNode := yamlMappingValue(root, "jobs")
	if jobsNode != nil && jobsNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(jobsNode.Content); i += 2 {
			key := jobsNode.Content[i]
			val := jobsNode.Content[i+1]
			jp := &preflightJobPos{id: key.Value, keyNode: key, node: val}
			if val.Kind == yaml.MappingNode {
				if k, v := yamlMappingPair(val, "uses"); k != nil {
					jp.usesKey, jp.usesVal = k, v
				}
				if k, v := yamlMappingPair(val, "with"); k != nil {
					jp.withKey, jp.withNode = k, v
				}
				if k, v := yamlMappingPair(val, "secrets"); k != nil {
					jp.secretKey, jp.secretNode = k, v
				}
			}
			d.jobs = append(d.jobs, jp)
			d.jobByID[jp.id] = jp
		}
	}
	if onNode := yamlMappingValue(root, "on"); onNode != nil && onNode.Kind == yaml.MappingNode {
		if wcNode := yamlMappingValue(onNode, "workflow_call"); wcNode != nil && wcNode.Kind == yaml.MappingNode {
			if outsNode := yamlMappingValue(wcNode, "outputs"); outsNode != nil && outsNode.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(outsNode.Content); i += 2 {
					d.callOutputs[outsNode.Content[i].Value] = outsNode.Content[i+1]
				}
			}
		}
	}
	return d, nil
}

// declaresWorkflowCall reports whether the document's `on:` names workflow_call.
func (d *preflightDoc) declaresWorkflowCall() bool {
	onNode := yamlMappingValue(d.root, "on")
	if onNode == nil {
		return false
	}
	switch onNode.Kind {
	case yaml.ScalarNode:
		return strings.TrimSpace(onNode.Value) == "workflow_call"
	case yaml.SequenceNode:
		return slices.ContainsFunc(onNode.Content, func(n *yaml.Node) bool {
			return n.Kind == yaml.ScalarNode && strings.TrimSpace(n.Value) == "workflow_call"
		})
	case yaml.MappingNode:
		return yamlMappingValue(onNode, "workflow_call") != nil
	}
	return false
}

func yamlMappingValue(m *yaml.Node, key string) *yaml.Node {
	_, v := yamlMappingPair(m, key)
	return v
}

func yamlMappingPair(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

// preflightOutputRef is one `(jobs|needs).<job>.outputs.<output>` reference found in an expression.
type preflightOutputRef struct {
	job    string
	output string
	line   int
	column int
}

var (
	preflightJobsOutputRefRegexp  = regexp.MustCompile(`jobs(?:\.([A-Za-z0-9_-]+)|\[\s*['"]([A-Za-z0-9_-]+)['"]\s*\])\.outputs(?:\.([A-Za-z0-9_]+)|\[\s*['"]([A-Za-z0-9_]+)['"]\s*\])`)
	preflightNeedsOutputRefRegexp = regexp.MustCompile(`needs(?:\.([A-Za-z0-9_-]+)|\[\s*['"]([A-Za-z0-9_-]+)['"]\s*\])\.outputs(?:\.([A-Za-z0-9_]+)|\[\s*['"]([A-Za-z0-9_]+)['"]\s*\])`)
	preflightCallerSecretRegexp   = regexp.MustCompile(`^\s*\$\{\{\s*secrets\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}\s*$`)
	preflightYAMLLineRegexp       = regexp.MustCompile(`line (\d+)`)
)

func extractOutputRefs(value string, re *regexp.Regexp, node *yaml.Node) []preflightOutputRef {
	matches := re.FindAllStringSubmatch(value, -1)
	if len(matches) == 0 {
		return nil
	}
	refs := make([]preflightOutputRef, 0, len(matches))
	for _, m := range matches {
		job := firstNonEmpty(m[1], m[2])
		out := firstNonEmpty(m[3], m[4])
		if job == "" || out == "" {
			continue
		}
		refs = append(refs, preflightOutputRef{job: job, output: out, line: nodeLine(node), column: nodeColumn(node)})
	}
	return refs
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func nodeLine(n *yaml.Node) int {
	if n == nil {
		return 0
	}
	return n.Line
}

func nodeColumn(n *yaml.Node) int {
	if n == nil {
		return 0
	}
	return n.Column
}

// lineFromError best-effort extracts a 1-based line from a parser/validator error.
func lineFromError(err error) int {
	if err == nil {
		return 0
	}
	if m := preflightYAMLLineRegexp.FindStringSubmatch(err.Error()); len(m) == 2 {
		var n int
		if _, scanErr := fmt.Sscanf(m[1], "%d", &n); scanErr == nil {
			return n
		}
	}
	return 0
}

type preflightNodeState struct {
	src     *preflightSource
	nodeDTO *api.ActionWorkflowPreflightNode
	doc     *preflightDoc
	wf      *model.Workflow
	call    *model.WorkflowCall
	callErr error
}

type preflightWalker struct {
	ctx    context.Context
	loader preflightLoader
	opts   PreflightOptions
	report *api.ActionWorkflowPreflight

	states    map[string]*preflightNodeState
	onStack   map[string]bool
	truncated bool
}

// analyzePreflightGraph resolves the call graph of root and returns a bounded, deterministic
// report. It performs only reads through loader and never touches run/job storage.
func analyzePreflightGraph(ctx context.Context, root *preflightSource, loader preflightLoader, opts PreflightOptions) *api.ActionWorkflowPreflight {
	opts = opts.withDefaults()
	w := &preflightWalker{
		ctx:     ctx,
		loader:  loader,
		opts:    opts,
		report:  &api.ActionWorkflowPreflight{Nodes: []*api.ActionWorkflowPreflightNode{}, Edges: []*api.ActionWorkflowPreflightEdge{}, Diagnostics: []*api.ActionWorkflowPreflightDiagnostic{}},
		states:  map[string]*preflightNodeState{},
		onStack: map[string]bool{},
	}
	w.visit(root, nil, true)
	w.finalize()
	return w.report
}

func (w *preflightWalker) visit(src *preflightSource, chain []*api.ActionWorkflowPreflightFrame, isRoot bool) {
	id := src.nodeID()
	state := &preflightNodeState{src: src}
	state.nodeDTO = &api.ActionWorkflowPreflightNode{
		ID:        id,
		Owner:     src.ownerName,
		Repo:      src.repoName,
		Path:      src.path,
		CommitSHA: src.commitSHA,
		IsRoot:    isRoot,
	}
	w.report.Nodes = append(w.report.Nodes, state.nodeDTO)
	w.states[id] = state
	w.onStack[id] = true
	defer delete(w.onStack, id)

	doc, err := parsePreflightDoc(src.content)
	if err != nil {
		w.addDiagnostic(preflightCodeWorkflowParseError, preflightSeverityError, err.Error(), src.path, lineFromError(err), 0, "", chain)
		return
	}
	state.doc = doc

	if _, err := jobparser.ValidateWorkflowStatic(src.content); err != nil {
		line, col, jobID := locateStaticError(err, doc)
		w.addDiagnostic(preflightCodeWorkflowInvalid, preflightSeverityError, err.Error(), src.path, line, col, jobID, chain)
	}
	if wf, err := jobparser.ReadWorkflow(src.content); err == nil {
		state.wf = wf
	}

	if call, err := jobparser.ParseWorkflowCallConfig(src.content); err == nil {
		state.call = call
		state.nodeDTO.WorkflowCall = contractDTO(call)
		w.checkCallOutputReferences(src, state, chain)
	} else {
		state.callErr = err
		// A malformed workflow_call contract on the requested entry file is a direct finding;
		// for reached nodes the incoming edge reports not_reusable/config invalid instead.
		if isRoot && doc.declaresWorkflowCall() {
			w.addDiagnostic(preflightCodeWorkflowCallConfigInvalid, preflightSeverityError, err.Error(), src.path, lineFromError(err), 0, "", chain)
		}
	}

	callByJob := map[string]*preflightNodeState{}
	for _, jp := range doc.jobs {
		if jp.usesKey == nil || jp.usesVal == nil {
			continue // ordinary job without a reusable `uses:` call
		}
		uses := strings.TrimSpace(jp.usesVal.Value)
		if uses == "" {
			continue
		}
		frame := &api.ActionWorkflowPreflightFrame{
			Owner: src.ownerName, Repo: src.repoName, Path: src.path, CommitSHA: src.commitSHA,
			JobID: jp.id, Line: jp.usesKey.Line, Uses: uses,
		}
		edge := &api.ActionWorkflowPreflightEdge{
			ID: id + "#" + jp.id, From: id, JobID: jp.id, File: src.path,
			Line: jp.usesKey.Line, Column: jp.usesKey.Column, Uses: uses,
		}
		w.report.Edges = append(w.report.Edges, edge)
		edgeChain := withFrame(chain, frame)

		ref, err := ResolveUses(w.ctx, uses)
		if err != nil {
			w.addDiagnostic(preflightCodeUsesInvalid, preflightSeverityError, err.Error(), src.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, edgeChain)
			continue
		}

		// The next node would be chain length + 2 levels deep (root is level 1).
		if len(chain)+2 > w.opts.MaxDepth {
			w.addDiagnostic(preflightCodeCallDepthExceeded, preflightSeverityError,
				fmt.Sprintf("reusable workflow call at %q exceeds the maximum of %d workflow levels, including the top-level caller", uses, w.opts.MaxDepth),
				src.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, edgeChain)
			continue
		}

		target, err := w.loader.LoadPreflightWorkflow(w.ctx, src, ref)
		if err != nil {
			code := preflightCodeReferenceUnresolved
			if _, ok := errors.AsType[*preflightUnreadableError](err); ok {
				code = preflightCodeReferenceUnreadable
			}
			w.addDiagnostic(code, preflightSeverityError, err.Error(), src.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, edgeChain)
			continue
		}
		targetID := target.nodeID()
		edge.To = targetID
		edge.ResolvedSHA = target.commitSHA

		if _, seen := w.states[targetID]; !seen && len(w.states) >= w.opts.MaxNodes {
			w.truncated = true
			w.addDiagnostic(preflightCodeGraphNodeLimit, preflightSeverityError,
				fmt.Sprintf("preflight resolved more than the maximum of %d distinct workflow files; further calls were not expanded", w.opts.MaxNodes),
				src.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, edgeChain)
			continue
		}

		targetState, seen := w.states[targetID]
		if !seen {
			w.visit(target, edgeChain, false)
			targetState = w.states[targetID]
		}
		callByJob[jp.id] = targetState

		w.checkCallContract(src, jp, targetState, edgeChain)

		if w.onStack[targetID] {
			w.addDiagnostic(preflightCodeCycle, preflightSeverityError,
				fmt.Sprintf("reusable workflow call cycle detected: %q", uses),
				src.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, edgeChain)
		}
	}

	w.checkNeedsOutputReferences(src, state, callByJob, chain)
}

// checkCallOutputReferences validates `on.workflow_call.outputs.*.value` references against
// the jobs and job outputs declared in the same file. These are deep errors that otherwise
// only surface when the call output is evaluated at run time.
func (w *preflightWalker) checkCallOutputReferences(src *preflightSource, state *preflightNodeState, chain []*api.ActionWorkflowPreflightFrame) {
	if state.call == nil || state.wf == nil {
		return
	}
	for _, name := range mapsKeys(state.call.Outputs) {
		out := state.call.Outputs[name]
		var valueNode *yaml.Node
		if outMap := state.doc.callOutputs[name]; outMap != nil {
			valueNode = yamlMappingValue(outMap, "value")
			if valueNode == nil {
				valueNode = outMap
			}
		}
		for _, ref := range extractOutputRefs(out.Value, preflightJobsOutputRefRegexp, valueNode) {
			job, ok := state.wf.Jobs[ref.job]
			if !ok {
				w.addDiagnostic(preflightCodeOutputReferenceInvalid, preflightSeverityError,
					fmt.Sprintf("workflow_call output %q references unknown job %q in %q", name, ref.job, out.Value),
					src.path, ref.line, ref.column, "", chain)
				continue
			}
			if _, ok := job.Outputs[ref.output]; !ok {
				w.addDiagnostic(preflightCodeOutputReferenceInvalid, preflightSeverityError,
					fmt.Sprintf("workflow_call output %q references job output %s.%s which is not declared", name, ref.job, ref.output),
					src.path, ref.line, ref.column, "", chain)
			}
		}
	}
}

// checkCallContract validates one call site's `with` and `secrets` against the callee's
// workflow_call schema, mirroring the run-time expansion checks with source positions.
func (w *preflightWalker) checkCallContract(caller *preflightSource, jp *preflightJobPos, target *preflightNodeState, chain []*api.ActionWorkflowPreflightFrame) {
	if target == nil || target.call == nil {
		if target != nil && target.callErr != nil {
			code := preflightCodeNotReusable
			if target.doc != nil && target.doc.declaresWorkflowCall() {
				code = preflightCodeWorkflowCallConfigInvalid
			}
			w.addDiagnostic(code, preflightSeverityError, target.callErr.Error(), caller.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, chain)
		}
		return
	}
	cfg := target.call

	declaredInputs := make(map[string]model.WorkflowCallInput, len(cfg.Inputs))
	for name, in := range cfg.Inputs {
		declaredInputs[strings.ToLower(name)] = in
	}

	if jp.withNode != nil {
		if jp.withNode.Kind != yaml.MappingNode {
			line, col := jp.withKey.Line, jp.withKey.Column
			if jp.withKey == nil {
				line, col = jp.usesKey.Line, jp.usesKey.Column
			}
			w.addDiagnostic(preflightCodeWithInvalid, preflightSeverityError, "caller `with` must be a mapping", caller.path, line, col, jp.id, chain)
		} else {
			provided := map[string]int{}
			for i := 0; i+1 < len(jp.withNode.Content); i += 2 {
				k, v := jp.withNode.Content[i], jp.withNode.Content[i+1]
				name := k.Value
				provided[strings.ToLower(name)] = k.Line
				input, ok := declaredInputs[strings.ToLower(name)]
				if !ok {
					w.addDiagnostic(preflightCodeInputUndeclared, preflightSeverityWarning,
						fmt.Sprintf("input %q is not declared in the referenced workflow", name),
						caller.path, k.Line, k.Column, jp.id, chain)
					continue
				}
				// Expression values are resolved with run-time contexts; only literal types can be checked statically.
				if strings.Contains(v.Value, "${{") {
					continue
				}
				var value any
				if err := v.Decode(&value); err != nil {
					continue
				}
				switch input.Type {
				case "boolean":
					if _, ok := value.(bool); !ok {
						w.addDiagnostic(preflightCodeInputTypeMismatch, preflightSeverityError,
							fmt.Sprintf("input %s: expected a boolean, got %T", name, value),
							caller.path, v.Line, v.Column, jp.id, chain)
					}
				case "number":
					switch value.(type) {
					case float64, int, int64, uint64:
					default:
						w.addDiagnostic(preflightCodeInputTypeMismatch, preflightSeverityError,
							fmt.Sprintf("input %s: expected a number, got %T", name, value),
							caller.path, v.Line, v.Column, jp.id, chain)
					}
				}
			}
			for _, name := range mapsKeys(cfg.Inputs) {
				input := cfg.Inputs[name]
				if _, ok := provided[strings.ToLower(name)]; ok || !input.Required || input.Default != "" {
					continue
				}
				line, col := jp.withKey.Line, jp.withKey.Column
				if jp.withKey == nil {
					line, col = jp.usesKey.Line, jp.usesKey.Column
				}
				w.addDiagnostic(preflightCodeInputRequiredMissing, preflightSeverityError,
					fmt.Sprintf("input %s is required, but not provided while calling", name),
					caller.path, line, col, jp.id, chain)
			}
		}
	} else {
		for _, name := range mapsKeys(cfg.Inputs) {
			input := cfg.Inputs[name]
			if input.Required && input.Default == "" {
				w.addDiagnostic(preflightCodeInputRequiredMissing, preflightSeverityError,
					fmt.Sprintf("input %s is required, but not provided while calling", name),
					caller.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, chain)
			}
		}
	}

	declaredSecrets := make(map[string]model.WorkflowCallSecret, len(cfg.Secrets))
	for name, sec := range cfg.Secrets {
		declaredSecrets[strings.ToLower(name)] = sec
	}
	if jp.secretNode == nil {
		// No secrets section: every required secret is missing (an explicit empty mapping is indistinguishable here,
		// and the run-time check has the same behavior for a non-inherit, empty mapping).
		for _, name := range mapsKeys(cfg.Secrets) {
			if cfg.Secrets[name].Required {
				w.addDiagnostic(preflightCodeSecretRequiredMissing, preflightSeverityError,
					fmt.Sprintf("secret %s is required, but not provided while calling", name),
					caller.path, jp.usesKey.Line, jp.usesKey.Column, jp.id, chain)
			}
		}
		return
	}
	sn := jp.secretNode
	if sn.Kind == yaml.ScalarNode && strings.TrimSpace(sn.Value) == "inherit" {
		// `secrets: inherit` forwards the caller's secrets verbatim, so required presence cannot be checked statically;
		// this matches the run-time behavior (a missing required secret surfaces at job runtime).
		return
	}
	if sn.Kind != yaml.MappingNode {
		line, col := jp.secretKey.Line, jp.secretKey.Column
		if jp.secretKey == nil {
			line, col = sn.Line, sn.Column
		}
		w.addDiagnostic(preflightCodeSecretValueInvalid, preflightSeverityError,
			"invalid secrets: section, expected mapping or 'inherit'", caller.path, line, col, jp.id, chain)
		return
	}

	providedAliases := map[string]int{}
	for i := 0; i+1 < len(sn.Content); i += 2 {
		k, v := sn.Content[i], sn.Content[i+1]
		alias := strings.ToUpper(k.Value)
		providedAliases[alias] = k.Line
		var sourceValue string
		if err := v.Decode(&sourceValue); err != nil {
			w.addDiagnostic(preflightCodeSecretValueInvalid, preflightSeverityError,
				fmt.Sprintf("decode secret %q: %v", k.Value, err), caller.path, v.Line, v.Column, jp.id, chain)
			continue
		}
		if !preflightCallerSecretRegexp.MatchString(sourceValue) {
			w.addDiagnostic(preflightCodeSecretValueInvalid, preflightSeverityError,
				fmt.Sprintf("caller secret %q value must be of the form ${{ secrets.NAME }}", k.Value),
				caller.path, v.Line, v.Column, jp.id, chain)
		}
	}
	for _, name := range mapsKeys(cfg.Secrets) {
		if cfg.Secrets[name].Required {
			if _, ok := providedAliases[strings.ToUpper(name)]; !ok {
				line, col := jp.secretKey.Line, jp.secretKey.Column
				if jp.secretKey == nil {
					line, col = sn.Line, sn.Column
				}
				w.addDiagnostic(preflightCodeSecretRequiredMissing, preflightSeverityError,
					fmt.Sprintf("secret %s is required, but not provided while calling", name),
					caller.path, line, col, jp.id, chain)
			}
		}
	}
	for alias, line := range providedAliases {
		if _, ok := declaredSecrets[strings.ToLower(alias)]; !ok {
			w.addDiagnostic(preflightCodeSecretUndeclared, preflightSeverityError,
				fmt.Sprintf("invalid secret, %s is not defined in the referenced workflow", alias),
				caller.path, line, 0, jp.id, chain)
		}
	}
}

// checkNeedsOutputReferences validates `needs.<callerJob>.outputs.<name>` references against
// the outputs declared by normal jobs or by the workflow_call contract of reusable call jobs.
func (w *preflightWalker) checkNeedsOutputReferences(src *preflightSource, state *preflightNodeState, callByJob map[string]*preflightNodeState, chain []*api.ActionWorkflowPreflightFrame) {
	if state.doc == nil {
		return
	}
	seen := map[string]bool{}
	walkYAMLScalars(state.doc.root, func(n *yaml.Node) {
		for _, ref := range extractOutputRefs(n.Value, preflightNeedsOutputRefRegexp, n) {
			key := fmt.Sprintf("%d:%s:%s", ref.line, ref.job, ref.output)
			if seen[key] {
				continue
			}
			seen[key] = true
			var declared map[string]string
			if target, ok := callByJob[ref.job]; ok && target.call != nil {
				declared = make(map[string]string, len(target.call.Outputs))
				for name := range target.call.Outputs {
					declared[name] = ""
				}
			} else if state.wf != nil {
				if job, ok := state.wf.Jobs[ref.job]; ok {
					declared = job.Outputs
				}
			}
			if declared == nil {
				continue // unknown job is reported by the static workflow validation
			}
			if _, ok := declared[ref.output]; !ok {
				w.addDiagnostic(preflightCodeOutputNotDeclared, preflightSeverityError,
					fmt.Sprintf("expression references needs.%s.outputs.%s, but that output is not declared", ref.job, ref.output),
					src.path, ref.line, ref.column, "", chain)
			}
		}
	})
}

func (w *preflightWalker) addDiagnostic(code, severity, message, file string, line, column int, jobID string, chain []*api.ActionWorkflowPreflightFrame) {
	if len(w.report.Diagnostics) >= w.opts.MaxDiagnostics {
		w.truncated = true
		return
	}
	chainCopy := make([]*api.ActionWorkflowPreflightFrame, 0, len(chain))
	for _, f := range chain {
		if f != nil {
			fc := *f
			chainCopy = append(chainCopy, &fc)
		}
	}
	w.report.Diagnostics = append(w.report.Diagnostics, &api.ActionWorkflowPreflightDiagnostic{
		Code: code, Severity: severity, Message: message, File: file,
		Line: line, Column: column, JobID: jobID, Chain: chainCopy,
	})
}

func (w *preflightWalker) finalize() {
	r := w.report
	sort.Slice(r.Nodes, func(i, j int) bool {
		a, b := r.Nodes[i], r.Nodes[j]
		if a.Owner != b.Owner {
			return a.Owner < b.Owner
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.CommitSHA < b.CommitSHA
	})
	sort.Slice(r.Edges, func(i, j int) bool {
		a, b := r.Edges[i], r.Edges[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.JobID < b.JobID
	})
	sort.Slice(r.Diagnostics, func(i, j int) bool {
		a, b := r.Diagnostics[i], r.Diagnostics[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Message < b.Message
	})

	r.Counts.Nodes = len(r.Nodes)
	r.Counts.Edges = len(r.Edges)
	r.Counts.Diagnostics = len(r.Diagnostics)
	for _, d := range r.Diagnostics {
		switch d.Severity {
		case preflightSeverityError:
			r.Counts.Errors++
		case preflightSeverityWarning:
			r.Counts.Warnings++
		}
	}
	r.Limits = api.ActionWorkflowPreflightLimits{
		MaxDepth: w.opts.MaxDepth, MaxNodes: w.opts.MaxNodes, MaxDiagnostics: w.opts.MaxDiagnostics,
	}
	r.Truncated = w.truncated || r.Counts.Nodes >= w.opts.MaxNodes || r.Counts.Diagnostics >= w.opts.MaxDiagnostics
	if r.Counts.Errors > 0 {
		r.Status = preflightStatusInvalid
	} else {
		r.Status = preflightStatusOK
	}
}

func contractDTO(call *model.WorkflowCall) *api.ActionWorkflowCallContract {
	c := &api.ActionWorkflowCallContract{
		Inputs:  []api.ActionWorkflowCallInput{},
		Secrets: []api.ActionWorkflowCallSecret{},
		Outputs: []api.ActionWorkflowCallOutput{},
	}
	for _, name := range mapsKeys(call.Inputs) {
		in := call.Inputs[name]
		c.Inputs = append(c.Inputs, api.ActionWorkflowCallInput{Name: name, Type: in.Type, Required: in.Required, Default: in.Default})
	}
	for _, name := range mapsKeys(call.Secrets) {
		c.Secrets = append(c.Secrets, api.ActionWorkflowCallSecret{Name: name, Required: call.Secrets[name].Required})
	}
	for _, name := range mapsKeys(call.Outputs) {
		c.Outputs = append(c.Outputs, api.ActionWorkflowCallOutput{Name: name, Value: call.Outputs[name].Value})
	}
	return c
}

func withFrame(chain []*api.ActionWorkflowPreflightFrame, frame *api.ActionWorkflowPreflightFrame) []*api.ActionWorkflowPreflightFrame {
	out := make([]*api.ActionWorkflowPreflightFrame, 0, len(chain)+1)
	out = append(out, chain...)
	out = append(out, frame)
	return out
}

func walkYAMLScalars(n *yaml.Node, fn func(*yaml.Node)) {
	if n == nil {
		return
	}
	if n.Kind == yaml.ScalarNode {
		fn(n)
	}
	for _, child := range n.Content {
		walkYAMLScalars(child, fn)
	}
}

// locateStaticError tries to attach a static validator error to the job it names.
func locateStaticError(err error, doc *preflightDoc) (line, column int, jobID string) {
	msg := err.Error()
	if m := regexp.MustCompile(`job "?([A-Za-z0-9_-]+)"?`).FindStringSubmatch(msg); len(m) == 2 {
		jobID = m[1]
		if jp, ok := doc.jobByID[jobID]; ok && jp.keyNode != nil {
			return jp.keyNode.Line, jp.keyNode.Column, jobID
		}
	}
	return lineFromError(err), 0, ""
}

// mapsKeys returns the sorted keys of a map (generic helper kept local to avoid a maps import churn).
func mapsKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
