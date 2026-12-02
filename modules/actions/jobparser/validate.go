// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package jobparser

import (
	"gitea.dev/actionslib/pkg/model"

	"go.yaml.in/yaml/v4"
)

// giteaOnlyJobKeys are Gitea extensions unknown to the shared workflow validator;
// they are stripped from the node copy handed to it while the real parser keeps them.
var giteaOnlyJobKeys = map[string]struct{}{
	"priority": {},
}

// stripGiteaOnlyJobKeys removes Gitea-specific job keys from a deep-enough node copy so
// the actionslib validator's GitHub key whitelist does not reject the whole workflow.
func stripGiteaOnlyJobKeys(doc *yaml.Node) {
	if doc.Kind == yaml.DocumentNode {
		doc = doc.Content[0]
	}
	if doc.Kind != yaml.MappingNode {
		return
	}
	jobs := mappingValue(doc, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		job := jobs.Content[i+1]
		if job.Kind != yaml.MappingNode {
			continue
		}
		kept := job.Content[:0]
		for j := 0; j+1 < len(job.Content); j += 2 {
			if _, ok := giteaOnlyJobKeys[job.Content[j].Value]; ok {
				continue
			}
			kept = append(kept, job.Content[j], job.Content[j+1])
		}
		job.Content = kept
	}
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func ValidateWorkflowStatic(content []byte) ([]*Event, error) {
	doc, err := resolveYamlAliases(content)
	if err != nil {
		return nil, err
	}
	// Keep unknown and case-distinct keys outside of jobs accepted for existing Gitea workflows.
	workflow, err := readWorkflowDoc(doc)
	if err != nil {
		return nil, err
	}
	events, err := ParseRawOn(&workflow.RawOn)
	if err != nil {
		return nil, err
	}
	stripGiteaOnlyJobKeys(doc)
	if err := model.ValidateWorkflow(doc); err != nil {
		return nil, err
	}
	return events, nil
}
