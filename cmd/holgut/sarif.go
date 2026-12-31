package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/source"
)

const sarifSchema = "https://docs.oasis-open.org/sarif/sarif/v2.1.0/os/schemas/sarif-schema-2.1.0.json"

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool struct {
		Driver struct {
			Name  string      `json:"name"`
			Rules []sarifRule `json:"rules"`
		} `json:"driver"`
	} `json:"tool"`
	ColumnKind string        `json:"columnKind"`
	Results    []sarifResult `json:"results"`
	Properties struct {
		Files    int `json:"files"`
		Errors   int `json:"errors"`
		Warnings int `json:"warnings"`
	} `json:"properties"`
}

type sarifRule struct {
	ID string `json:"id"`
}

type sarifResult struct {
	RuleID    string `json:"ruleId"`
	RuleIndex int    `json:"ruleIndex"`
	Level     string `json:"level"`
	Message   struct {
		Text string `json:"text"`
	} `json:"message"`
	Locations  []sarifLocation `json:"locations"`
	Properties struct {
		Direction string `json:"direction,omitempty"`
	} `json:"properties"`
}

type sarifLocation struct {
	Physical struct {
		Artifact sarifArtifact `json:"artifactLocation"`
		Region   *sarifRegion  `json:"region,omitempty"`
	} `json:"physicalLocation"`
}

type sarifArtifact struct {
	URI    string `json:"uri"`
	BaseID string `json:"uriBaseId,omitempty"`
}

type sarifRegion struct {
	Line   int `json:"startLine"`
	Column int `json:"startColumn"`
}

func writeSARIF(w io.Writer, report source.ValidationReport) error {
	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve SARIF source root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve SARIF source root: %w", err)
	}
	run := sarifRun{ColumnKind: "unicodeCodePoints", Results: make([]sarifResult, 0, len(report.Findings))}
	run.Tool.Driver.Name = "holgut"
	run.Tool.Driver.Rules = []sarifRule{}
	run.Properties.Files = report.Files
	run.Properties.Errors = report.Errors
	run.Properties.Warnings = report.Warnings

	// Findings are sorted by path. Resolve each path once, and number rules
	// in order of first occurrence without iterating over a map.
	ruleIndexes := make(map[string]int)
	var lastPath string
	var artifact sarifArtifact
	for _, f := range report.Findings {
		index, found := ruleIndexes[f.Code]
		if !found {
			index = len(run.Tool.Driver.Rules)
			ruleIndexes[f.Code] = index
			run.Tool.Driver.Rules = append(run.Tool.Driver.Rules, sarifRule{ID: f.Code})
		}
		directory := f.Code == "HG_NO_FILES" || f.Code == "HG_READ_DIR"
		if lastPath != f.Path {
			artifact = sarifPath(root, f.Path, directory)
			lastPath = f.Path
		}
		var location sarifLocation
		location.Physical.Artifact = artifact
		if !directory {
			location.Physical.Region = &sarifRegion{Line: f.Line, Column: f.Column}
		}
		result := sarifResult{RuleID: f.Code, RuleIndex: index, Locations: []sarifLocation{location}}
		switch f.Severity {
		case "warn":
			result.Level = "warning"
		case "info":
			result.Level = "note"
		default:
			result.Level = "error"
		}
		// Literal braces in filenames must not become SARIF argument placeholders.
		result.Message.Text = strings.ReplaceAll(strings.ReplaceAll(f.Message, "{", "{{"), "}", "}}")
		if f.Direction != "" {
			result.Properties.Direction = string(f.Direction)
			result.Message.Text = "[" + string(f.Direction) + "] " + result.Message.Text
		}
		run.Results = append(run.Results, result)
	}
	return json.NewEncoder(w).Encode(sarifLog{Schema: sarifSchema, Version: "2.1.0", Runs: []sarifRun{run}})
}

func sarifPath(root, path string, directory bool) sarifArtifact {
	inputName := filepath.Base(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	// Missing files and broken links are findings too. Keep the input path
	// when there is no canonical target.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	relative, err := filepath.Rel(root, path)
	var baseID string
	if err != nil || !filepath.IsLocal(relative) {
		// A report may be published. Never embed an external checkout path.
		baseID = "%MIGRATIONSDIR%"
		relative = inputName
		if directory {
			relative = "."
		}
	}
	u := url.URL{Path: filepath.ToSlash(relative)}
	if directory {
		u.Path += "/"
	}
	return sarifArtifact{URI: u.String(), BaseID: baseID}
}
