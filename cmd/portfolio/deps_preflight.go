package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// This preflight has no success path. Neither a caller's guard string nor
// permission to write a private catalog establishes source read authority.
type scanRefusal string

const (
	invalidArgs           scanRefusal = "invalid_arguments"
	invalidSelector       scanRefusal = "invalid_selector"
	unsupportedVisibility scanRefusal = "unsupported_visibility"
	guardDenied           scanRefusal = "guard_denied"
	readAuthorityRequired scanRefusal = "read_authority_required"
)

func refuseBoundedScan(args []string, stderr io.Writer) int {
	reason := preflightTargets(args)
	_, _ = fmt.Fprintf(stderr, "error: deps scan code=%s\n", reason)
	switch reason {
	case guardDenied, unsupportedVisibility, readAuthorityRequired:
		return 3
	default:
		return 2
	}
}

func preflightTargets(args []string) scanRefusal {
	var workspace string
	options := make(map[string]string)
	for i := 0; i < len(args); i++ {
		key, value, inline := strings.Cut(args[i], "=")
		switch key {
		case "--targets", "--out-json", "--out-md", "--out-receipt":
			if !inline {
				i++
				if i == len(args) {
					return invalidArgs
				}
				value = args[i]
			}
			if options[key] != "" || strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
				return invalidArgs
			}
			options[key] = value
		default:
			if workspace != "" || strings.HasPrefix(key, "-") || strings.TrimSpace(args[i]) == "" {
				return invalidArgs
			}
			workspace = args[i]
		}
	}
	if workspace == "" || len(options) != 4 {
		return invalidArgs
	}

	// Compare lexical destinations only. No checkout or output probes.
	root, err := filepath.Abs(workspace)
	if err != nil {
		return invalidArgs
	}
	input, err := filepath.Abs(options["--targets"])
	if err != nil || input == root {
		return invalidArgs
	}
	seen := map[string]bool{input: true}
	for _, key := range []string{"--out-json", "--out-md", "--out-receipt"} {
		path := filepath.Clean(options[key])
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || !filepath.IsLocal(rel) || seen[path] {
			return invalidArgs
		}
		seen[path] = true
	}
	return checkTargetFile(options["--targets"])
}

func checkTargetData(data []byte) scanRefusal {
	if !utf8.Valid(data) {
		return invalidSelector
	}
	var rows []json.RawMessage
	if json.Unmarshal(data, &rows) != nil {
		return invalidSelector
	}
	var targets [3]scanTarget
	if len(rows) != len(targets) {
		return "target_count"
	}

	// Classify the entire batch in a fixed order regardless of row order.
	for i, raw := range rows {
		if !targets[i].decode(raw) {
			return invalidSelector
		}
	}
	repos, checkouts, ids := map[string]bool{}, map[string]bool{}, map[int64]bool{}
	for _, t := range targets {
		repo, checkout := strings.ToLower(t.repo), strings.ToLower(t.checkout)
		if repos[repo] || checkouts[checkout] || ids[t.id] {
			return "duplicate_target"
		}
		repos[repo], checkouts[checkout], ids[t.id] = true, true, true
	}
	for _, t := range targets {
		if t.visibility != "PRIVATE" {
			return unsupportedVisibility
		}
	}
	for _, t := range targets {
		if t.guard != "approved" {
			return guardDenied
		}
	}
	return readAuthorityRequired
}

type scanTarget struct {
	repo, checkout, ref, sha, tree, visibility, guard string
	id                                                int64
}

var (
	selectorRepo   = regexp.MustCompile(`^[a-zA-Z0-9][-a-zA-Z0-9]*/[a-zA-Z0-9_][-a-zA-Z0-9_.]*$`)
	targetCheckout = regexp.MustCompile(`^[a-zA-Z0-9_][-a-zA-Z0-9_.]*$`)
	targetOID      = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Each field must occur exactly once, including after JSON escape decoding.
// The surrounding array decoder already validated each complete JSON value.
func (t *scanTarget) decode(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return false
	}
	fields := map[string]any{
		"repo": &t.repo, "repository_id": &t.id, "source_ref": &t.ref, "source_sha": &t.sha,
		"tree": &t.tree, "visibility": &t.visibility, "checkout": &t.checkout, "guard": &t.guard,
	}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || d.Decode(fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	branch, ok := strings.CutPrefix(t.ref, "refs/heads/")
	if !ok || len(branch) > 1024 || strings.Contains(branch, "..") || strings.HasSuffix(branch, ".") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if !targetCheckout.MatchString(part) || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return len(fields) == 0 && t.id > 0 && selectorRepo.MatchString(t.repo) && targetCheckout.MatchString(t.checkout) &&
		targetOID.MatchString(t.sha) && targetOID.MatchString(t.tree) && t.visibility != "" && t.guard != ""
}
