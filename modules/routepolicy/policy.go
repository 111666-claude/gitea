// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package routepolicy implements the administrator-configurable anonymous
// access route policy layered on top of REQUIRE_SIGNIN_VIEW.
//
// Rules are evaluated against the route pattern registered in the chi router
// (for example "/{username}/{reponame}/issues") together with the HTTP
// method, never against the raw request URL. Percent-encoding or path
// normalization therefore cannot make a request match a different category.
//
// A rule only decides whether the sign-in-view gate applies to an anonymous
// request. Repository, organization and package permission checks still run
// afterwards and remain the final access decision.
package routepolicy

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Decision is the outcome of evaluating a request against a Policy.
type Decision int

const (
	// DecisionDefault means no rule matched; the legacy REQUIRE_SIGNIN_VIEW
	// behavior (strict/expensive/off) stays in charge.
	DecisionDefault Decision = iota
	// DecisionAllow means an explicit rule permits anonymous access to this
	// registered route category, overriding the strict sign-in view gate.
	DecisionAllow
	// DecisionRequireSignIn means an explicit rule forces anonymous visitors
	// to sign in for this registered route category.
	DecisionRequireSignIn
)

// Action is the configured effect of a rule.
type Action string

const (
	// ActionAllow opens the matched route category to anonymous viewers.
	ActionAllow Action = "allow"
	// ActionRequireSignIn protects the matched route category from anonymous viewers.
	ActionRequireSignIn Action = "require-signin"
)

// Rule is one validated policy entry.
type Rule struct {
	// Methods is the set of upper-cased HTTP methods this rule applies to.
	// An empty set means every method.
	Methods map[string]struct{}
	// Route is the configured registered route pattern, preserved as written.
	Route string
	// Action is the rule's decision.
	Action Action

	segments []routeSegment
	subtree  bool
}

// Policy is an immutable, ordered list of rules. The first matching rule wins.
type Policy struct {
	rules []*Rule
}

// Empty reports whether the policy contains no rules. An empty policy keeps
// the legacy behavior exactly.
func (p *Policy) Empty() bool {
	return p == nil || len(p.rules) == 0
}

// Rules returns the compiled rules (mainly for tests and diagnostics).
func (p *Policy) Rules() []*Rule {
	if p == nil {
		return nil
	}
	return p.rules
}

// Decide evaluates the policy for an HTTP method and the registered route
// pattern (chi RoutePattern). It is safe to call on a nil policy.
func (p *Policy) Decide(method, registeredRoutePattern string) Decision {
	if p.Empty() {
		return DecisionDefault
	}
	actualSegments, _, err := parseRoutePattern(registeredRoutePattern)
	if err != nil {
		// The pattern comes from the router itself, so this never happens;
		// fail closed by treating the request as unmatched (legacy gate).
		return DecisionDefault
	}
	for _, rule := range p.rules {
		if rule.matches(method, actualSegments) {
			switch rule.Action {
			case ActionAllow:
				return DecisionAllow
			case ActionRequireSignIn:
				return DecisionRequireSignIn
			}
		}
	}
	return DecisionDefault
}

// Parse compiles policy text. Rules are separated by newlines, "|" or ";".
// Each rule is "<methods> <route-pattern> <action>" where methods is a
// comma-separated list (or "*" for all methods) and may be omitted.
func Parse(text string) (*Policy, error) {
	policy := &Policy{}
	for i, record := range splitRecords(text) {
		record = strings.TrimSpace(record)
		if record == "" || strings.HasPrefix(record, "#") {
			continue
		}
		rule, err := parseRule(record)
		if err != nil {
			return nil, fmt.Errorf("route policy rule %d: %w", i+1, err)
		}
		policy.rules = append(policy.rules, rule)
	}
	return policy, nil
}

func splitRecords(text string) []string {
	// Newlines are the natural separator for multi-line INI values; "|" is
	// INI-safe on a single line (";" and "#" are treated as INI comments).
	// ";" is still accepted for callers that pass the raw rule text.
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '|' || r == ';'
	})
	return fields
}

func parseRule(record string) (*Rule, error) {
	fields := strings.Fields(record)
	if len(fields) < 2 {
		return nil, fmt.Errorf("expected \"[methods] <route-pattern> <action>\", got %q", record)
	}

	action, err := parseAction(strings.ToLower(fields[len(fields)-1]))
	if err != nil {
		return nil, err
	}

	// The route is the first field starting with "/"; everything before it is
	// the optional methods list, and exactly the action must follow it.
	routePos := -1
	for i, field := range fields {
		if strings.HasPrefix(field, "/") {
			routePos = i
			break
		}
	}
	if routePos == -1 {
		return nil, fmt.Errorf("missing route pattern in %q", record)
	}
	if routePos != len(fields)-2 {
		return nil, fmt.Errorf("expected \"[methods] <route-pattern> <action>\", got %q", record)
	}
	route := fields[routePos]
	// Joining without spaces keeps "GET, POST" (split into "GET," and "POST")
	// as the comma-separated "GET,POST"; methods are documented as comma list.
	methodsField := strings.Join(fields[:routePos], "")
	methods, err := parseMethods(methodsField)
	if err != nil {
		return nil, err
	}

	segments, subtree, err := parseRoutePattern(route)
	if err != nil {
		return nil, fmt.Errorf("invalid route pattern %q: %w", route, err)
	}

	return &Rule{
		Methods:  methods,
		Route:    route,
		Action:   action,
		segments: segments,
		subtree:  subtree,
	}, nil
}

func parseAction(s string) (Action, error) {
	switch s {
	case string(ActionAllow):
		return ActionAllow, nil
	case string(ActionRequireSignIn), "deny":
		return ActionRequireSignIn, nil
	default:
		return "", fmt.Errorf("invalid action %q: want %q or %q", s, ActionAllow, ActionRequireSignIn)
	}
}

func parseMethods(s string) (map[string]struct{}, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return map[string]struct{}{}, nil // no methods restriction
	}
	if s == "*" || strings.EqualFold(s, "ANY") {
		return map[string]struct{}{}, nil // every method
	}
	methods := make(map[string]struct{})
	for m := range strings.SplitSeq(s, ",") {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m == "" {
			continue
		}
		if !validHTTPMethod(m) {
			return nil, fmt.Errorf("unsupported HTTP method %q", m)
		}
		methods[m] = struct{}{}
	}
	if len(methods) == 0 {
		return nil, fmt.Errorf("empty methods list in %q", s)
	}
	return methods, nil
}

func validHTTPMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return true
	}
	return false
}

func (r *Rule) methodMatches(method string) bool {
	if len(r.Methods) == 0 {
		return true
	}
	method = strings.ToUpper(method)
	if _, ok := r.Methods[method]; ok {
		return true
	}
	// HEAD is GET without a body; a rule protecting GET must also cover HEAD,
	// otherwise a HEAD request could bypass a method-scoped deny rule.
	if method == http.MethodHead {
		if _, ok := r.Methods[http.MethodGet]; ok {
			return true
		}
	}
	return false
}

func (r *Rule) matches(method string, actualSegments []routeSegment) bool {
	if !r.methodMatches(method) {
		return false
	}
	return matchRouteSegments(r.segments, r.subtree, actualSegments)
}

// routeSegment is one slash-delimited piece of a route template.
type routeSegment struct {
	literal      string // exact static text, when the segment is not a placeholder
	isParam      bool   // a chi "{name}" or "{name:regex}" placeholder
	regexLiteral string // plain-literal regex constraint of a param, e.g. "issues" in {type:issues}
	isWildcard   bool   // the "*" catch-all segment
}

func parseRoutePattern(route string) (segments []routeSegment, subtree bool, err error) {
	if strings.ContainsAny(route, " \t?#") {
		return nil, false, errors.New("route patterns must not contain whitespace, query strings or fragments")
	}
	if route == "/" {
		return nil, false, nil
	}

	normalized := route
	switch {
	case strings.HasSuffix(normalized, "/*"):
		subtree = true
		normalized = strings.TrimSuffix(normalized, "/*")
	case strings.HasSuffix(normalized, "/"):
		subtree = true
		normalized = strings.TrimSuffix(normalized, "/")
	}

	parts := strings.Split(normalized, "/")
	// The leading "/" produces an empty first part.
	for _, part := range parts[1:] {
		if part == "" {
			return nil, false, errors.New("empty segment (repeated or trailing slash)")
		}
		seg, err := parseRouteSegment(part)
		if err != nil {
			return nil, false, err
		}
		segments = append(segments, seg)
	}
	return segments, subtree, nil
}

func parseRouteSegment(part string) (routeSegment, error) {
	if part == "*" {
		return routeSegment{isWildcard: true}, nil
	}
	if !strings.HasPrefix(part, "{") {
		return routeSegment{literal: part}, nil
	}
	// Find the matching closing brace while respecting braces inside a regex
	// constraint such as {sha:[a-f0-9]{7,64}$}.
	depth := 0
	end := -1
	for i, ch := range part {
		switch ch {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		}
	}
	if end != len(part)-1 || end < 2 {
		return routeSegment{}, fmt.Errorf("malformed parameter segment %q", part)
	}
	inner := part[1:end]
	name, regex, hasRegex := strings.Cut(inner, ":")
	if name == "" && hasRegex && regex == "" {
		return routeSegment{}, fmt.Errorf("malformed parameter segment %q", part)
	}
	seg := routeSegment{isParam: true}
	if hasRegex && isPlainLiteralRegex(regex) {
		seg.regexLiteral = regex
	}
	return seg, nil
}

// isPlainLiteralRegex reports whether a chi param regex constraint is a plain
// literal or a pipe-separated list of plain literals (for example "issues"
// or "patch|diff"). Such constraints can be compared against static rule
// segments without compiling the expression.
func isPlainLiteralRegex(regex string) bool {
	if regex == "" {
		return false
	}
	for alternative := range strings.SplitSeq(regex, "|") {
		if alternative == "" {
			return false
		}
		for _, r := range alternative {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
				return false
			}
		}
	}
	return true
}

func matchRouteSegments(ruleSegs []routeSegment, ruleSubtree bool, actualSegs []routeSegment) bool {
	if ruleSubtree {
		if len(actualSegs) < len(ruleSegs) {
			return false
		}
		for i, ruleSeg := range ruleSegs {
			if !segmentMatches(ruleSeg, actualSegs[i]) {
				return false
			}
		}
		return true
	}

	if len(ruleSegs) != len(actualSegs) {
		return false
	}
	for i, ruleSeg := range ruleSegs {
		if !segmentMatches(ruleSeg, actualSegs[i]) {
			return false
		}
	}
	return true
}

func segmentMatches(rule, actual routeSegment) bool {
	if rule.isWildcard {
		return true
	}
	if rule.isParam {
		if !actual.isParam {
			// A rule naming a parameterized category does not match a
			// different fully-static registered route (e.g. /user/login).
			return false
		}
		// Both sides are placeholders: parameter names do not matter, but
		// plain-literal regex constraints must agree (issues vs pulls).
		return paramConstraintsCompatible(rule.regexLiteral, actual.regexLiteral)
	}
	// The rule segment is static text.
	if actual.isWildcard {
		return false
	}
	if actual.isParam {
		// A human-written category word such as "issues" matches a registered
		// constrained parameter "{type:issues}".
		if actual.regexLiteral != "" {
			for alternative := range strings.SplitSeq(actual.regexLiteral, "|") {
				if alternative == rule.literal {
					return true
				}
			}
		}
		return false
	}
	return rule.literal == actual.literal
}

// paramConstraintsCompatible compares the plain-literal constraints of two
// parameter segments. An unconstrained or complex-regex parameter matches any
// other parameter; two plain-literal constraints must share an alternative.
func paramConstraintsCompatible(ruleConstraint, actualConstraint string) bool {
	if ruleConstraint == "" || actualConstraint == "" {
		return true
	}
	ruleAlts := strings.Split(ruleConstraint, "|")
	for actualAlt := range strings.SplitSeq(actualConstraint, "|") {
		if slices.Contains(ruleAlts, actualAlt) {
			return true
		}
	}
	return false
}
