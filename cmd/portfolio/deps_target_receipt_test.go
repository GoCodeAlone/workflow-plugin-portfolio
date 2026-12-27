//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/deps"
	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/visibility"
)

// Proposed private CLI contract only. The ordinary catalog remains schema v1.
// No release, operator identity or signed approval is inferred from this fixture.
type pilotPin struct {
	Repo       string `json:"repo"`
	ID         int64  `json:"repository_id"`
	Ref        string `json:"source_ref"`
	SHA        string `json:"source_sha"`
	Tree       string `json:"tree"`
	Visibility string `json:"visibility"`
}

type pilotTarget struct {
	pilotPin
	Checkout string `json:"checkout"`
	Guard    string `json:"guard"`
}

type pilotReceipt struct {
	Input      string `json:"targets_sha256"`
	JSON       string `json:"json_sha256"`
	Markdown   string `json:"markdown_sha256"`
	Limited    bool   `json:"limited"`
	Requested  int    `json:"requested"`
	Scanned    int    `json:"scanned"`
	Incomplete *int   `json:"incomplete"`
	Excluded   *int   `json:"excluded"`
	Targets    []struct {
		Before pilotPin          `json:"before"`
		After  pilotPin          `json:"after"`
		Status string            `json:"status"`
		Blobs  map[string]string `json:"manifest_blobs"`
	} `json:"targets"`
}

func pilotWrite(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func pilotJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func pilotHash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Keep the real git executable available only for fixture construction and
// approved read-only calls. A blocked call leaves evidence even if swallowed.
// gh accepts only the V7 lookup and a single-repository GraphQL lookup with
// owner/name variables. A second observation has its own independent response.
const pilotGH = `#!/bin/sh
set -eu
deny() { echo forbidden >> "$PILOT_CASE/events"; exit 91; }
if [ "$*" = "repo view github.com/$PILOT_OWNER --json nameWithOwner,visibility" ]; then
	echo visibility >> "$PILOT_CASE/events"
	printf '{"nameWithOwner":"%s","visibility":"%s"}\n' "$PILOT_OWNER" "$PILOT_VISIBILITY"
	exit 0
fi
[ "$#" -eq 10 ] || deny
[ "$1 $2 $3 $4" = "api graphql --hostname github.com" ] || deny
shift 4
owner= name= query=
while [ "$#" -gt 0 ]; do
	[ "$#" -ge 2 ] && [ "$1" = "-f" ] || deny
	case "$2" in
	owner=*) [ -z "$owner" ] || deny; owner=${2#owner=} ;;
	name=*) [ -z "$name" ] || deny; name=${2#name=} ;;
	query=*) [ -z "$query" ] || deny; query=${2#query=} ;;
	*) deny ;;
	esac
	shift 2
done
[ "$owner" = pilot-fixture ] || deny
case "$name" in alpha|beta|gamma) ;; *) deny ;; esac
# Only the single variable-bound repository selection is supported. Reject
# literals and comments even if they contain a copy of the expected selection.
case "$query" in *'"'*|*'#'*|*organization*|*repositories*) deny ;; esac
set -f
IFS="$IFS,"
compact=
for token in $query; do
	# Preserve the argument boundary even for GraphQL's optional commas.
	case "$compact/$token" in
	*'$owner/name'*|*'$name/owner'*) compact="$compact," ;;
	esac
	compact="$compact$token"
done
case "$compact" in
query*'($owner:String!$name:String!){'*|query*'($name:String!$owner:String!){'*) ;;
*) deny ;;
esac
selection=${compact#*\{}
case "$selection" in
'repository(owner:$owner,name:$name){'*|'repository(name:$name,owner:$owner){'*) ;;
*) deny ;;
esac
case "${selection#repository}" in *repository*) deny ;; esac
for field in databaseId nameWithOwner visibility isArchived isEmpty isFork; do
	case "$selection" in *"$field"*) ;; *) deny ;; esac
done
case "$selection" in
*'defaultBranchRef{nametarget{__typename...onCommit{oidtree{oid}}}}'*) ;;
*) deny ;;
esac
file="$PILOT_CASE/$name"
if [ -f "$file.seen" ]; then
	echo "$name after" >> "$PILOT_CASE/events"
	IFS= read -r response < "$file.after"
else
	: > "$file.seen"
	echo "$name before" >> "$PILOT_CASE/events"
	IFS= read -r response < "$file.before"
fi
printf '%s\n' "$response"
`

const pilotGit = `#!/bin/sh
set -eu
deny() { echo forbidden >> "$PILOT_CASE/events"; exit 92; }
[ "$#" -ge 3 ] || deny
[ "$1" = -C ] || deny
case "$2" in
--targets) echo unsupported >> "$PILOT_CASE/events"; exit 93 ;;
"$PILOT_ROOT"|"$PILOT_BATCH") name=recipient ;;
"$PILOT_ROOT/alpha"|"$PILOT_ROOT/beta"|"$PILOT_ROOT/gamma") name=${2##*/} ;;
*) deny ;;
esac
case "$3" in
rev-parse)
	# Record only completed resolution of the actual named default, never
	# a prefix match, a tree lookup or verification of the pinned SHA alone.
	for ref in "$@"; do :; done
	case "$ref" in
	refs/remotes/origin/reviewed|refs/heads/reviewed|'refs/remotes/origin/reviewed^{commit}'|'refs/heads/reviewed^{commit}')
		oid=$("$PILOT_GIT" "$@") || exit $?
		IFS=" " read -r sha blob < "$PILOT_CASE/$name.pins" || deny
		if [ "$oid" = "$sha" ]; then result=matched; else result=stale; fi
		echo "checked-$name-default-$result" >> "$PILOT_CASE/events"
		printf '%s\n' "$oid"
		exit 0 ;;
	esac ;;
check-ref-format) ;;
remote)
	[ "$4" = get-url ] || deny
	if [ "$#" = 6 ] && [ "$5 $6" = "--all origin" ]; then
		origins=$("$PILOT_GIT" "$@") || exit $?
		echo "checked-$name-origins" >> "$PILOT_CASE/events"
		printf '%s\n' "$origins"
		exit 0
	fi ;;
ls-tree|cat-file)
	[ "$name" != recipient ] || deny
	IFS=" " read -r sha blob < "$PILOT_CASE/$name.pins" || deny
	case "$3" in
	ls-tree) case " $* " in *" $sha "*) ;; *) deny ;; esac ;;
	cat-file) [ "$#" = 5 ] && [ "$4" = blob ] && [ "$5" = "$blob" ] || deny ;;
	esac
	echo "$name $3" >> "$PILOT_CASE/events" ;;
*) deny ;;
esac
exec "$PILOT_GIT" "$@"
`

func pilotWorkspace(t *testing.T, git, scenario string) (string, []pilotTarget, map[string]string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "GIT_") || strings.HasPrefix(key, "GH_") || strings.HasPrefix(key, "GITHUB_") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	for key, value := range map[string]string{
		"HOME": base, "XDG_CONFIG_HOME": base, "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_ALLOW_PROTOCOL": "", "GIT_TERMINAL_PROMPT": "0", "GIT_NO_LAZY_FETCH": "1", "GIT_NO_REPLACE_OBJECTS": "1",
		"GIT_DEFAULT_HASH": "sha1", "GIT_CEILING_DIRECTORIES": base,
		// Identical commits across fresh roots isolate origin and local-ref changes.
		"GIT_AUTHOR_DATE": "2025-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2025-01-01T00:00:00Z",
	} {
		t.Setenv(key, value)
	}
	seed := t.TempDir()
	t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())
	if err := os.Symlink(git, filepath.Join(seed, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", seed)
	ws := filepath.Join(base, "recipient")
	makeFixtureGitRepoWithFiles(t, ws, "https://github.com/"+visibility.DefaultTargetRepo+".git", map[string]string{"README.md": "fixture"})
	var targets []pilotTarget
	blobs := map[string]string{}
	for i, name := range []string{"alpha", "beta", "gamma", "decoy"} {
		dir := filepath.Join(ws, name)
		repo := "pilot-fixture/" + name
		body := fmt.Sprintf("module example.invalid/%s\n\nrequire example.invalid/library v1.0.%d\n", name, i)
		makeFixtureGitRepoWithFiles(t, dir, "https://github.com/"+repo+".git", map[string]string{"go.mod": strings.Replace(body, "v1.0.", "v1.9.", 1)})
		if name == "decoy" {
			continue
		}
		run := func(args ...string) string {
			t.Helper()
			out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(string(out))
		}
		// Neither HEAD, main nor dirty files can substitute for the named default.
		run("checkout", "-qb", "reviewed")
		pilotWrite(t, filepath.Join(dir, "go.mod"), body+"// synthetic-body-marker\n", 0600)
		run("commit", "-qam", "approved")
		run("update-ref", "refs/remotes/origin/reviewed", "HEAD")
		pin := pilotPin{Repo: repo, ID: int64(7001 + i), Ref: "refs/heads/reviewed", SHA: run("rev-parse", "HEAD"), Tree: run("rev-parse", "HEAD^{tree}"), Visibility: "PRIVATE"}
		blobs[repo] = run("rev-parse", "HEAD:go.mod")
		targets = append(targets, pilotTarget{pin, name, "approved"})
		run("checkout", "-q", "main")
		if i == 0 {
			// Keep the name, repository ID, refs and all objects unchanged.
			const foreign = "https://github.com/synthetic-origin-marker/alpha.git"
			switch scenario {
			case "ssh_origin":
				run("remote", "set-url", "origin", "ssh://git@github.com/"+repo+".git")
			case "scp_origin":
				run("remote", "set-url", "origin", "git@github.com:"+repo+".git")
			case "foreign_origin":
				run("remote", "set-url", "origin", foreign)
			case "ambiguous_origin":
				run("remote", "set-url", "--add", "origin", foreign)
			}
		}
		if scenario == "stale_local_refs_"+name {
			// Change only the local named refs. The approved object and its tree
			// remain accessible by ID, and neither metadata response changes.
			old := run("rev-parse", "HEAD")
			for _, ref := range []string{"refs/remotes/origin/reviewed", pin.Ref} {
				run("update-ref", ref, old, pin.SHA)
				if run("rev-parse", ref+"^{commit}") != old {
					t.Fatal("failed to set stale local ref")
				}
			}
			if old == pin.SHA || run("rev-parse", pin.SHA+"^{tree}") != pin.Tree {
				t.Fatal("stale refs require a distinct, available pinned object")
			}
		}
		pilotWrite(t, filepath.Join(dir, "go.mod"), "module example.invalid/dirty\n", 0600)
	}
	bin := t.TempDir()
	pilotWrite(t, filepath.Join(bin, "git"), pilotGit, 0700)
	pilotWrite(t, filepath.Join(bin, "gh"), pilotGH, 0700)
	t.Setenv("PATH", bin)
	t.Setenv("PILOT_GIT", git)
	t.Setenv("PILOT_ROOT", ws)
	t.Setenv("PILOT_OWNER", visibility.DefaultTargetRepo)
	return ws, targets, blobs
}

func pilotMetadata(t *testing.T, pin pilotPin) string {
	t.Helper()
	return pilotJSON(t, map[string]any{"data": map[string]any{"repository": map[string]any{
		"databaseId": pin.ID, "nameWithOwner": pin.Repo, "visibility": pin.Visibility,
		"isArchived": false, "isEmpty": false, "isFork": false,
		"defaultBranchRef": map[string]any{"name": strings.TrimPrefix(pin.Ref, "refs/heads/"),
			"target": map[string]any{"__typename": "Commit", "oid": pin.SHA, "tree": map[string]string{"oid": pin.Tree}}},
	}}})
}

// --targets comes first deliberately. On the old CLI the unknown option
// becomes the workspace path. The Git shim refuses it before any fallback
// discovery. That RED is a missing feature, never a successful denial.
func TestDepsScanExplicitThreeTargetReceipt(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(git) {
		t.Fatal("isolated fixture requires git")
	}
	root, targets, objects := pilotWorkspace(t, git, "")
	var firstPair [2]string
	// Proposed bounded-mode refusals use a standalone code=<reason> field.
	// V7 retains the existing private-output diagnostic and exit status.
	for _, tc := range []struct{ name, diagnostic string }{
		{"approved", ""}, {"reordered", ""}, {"ssh_origin", ""}, {"scp_origin", ""},
		{"null", "target_count"}, {"empty", "target_count"}, {"short", "target_count"}, {"oversize", "target_count"},
		{"duplicate", "duplicate_target"}, {"duplicate_id", "duplicate_target"}, {"same_checkout", "duplicate_target"},
		{"wrong_id", "identity_mismatch"}, {"wrong_name", "identity_mismatch"},
		{"foreign_origin", "origin_mismatch"}, {"ambiguous_origin", "ambiguous_origin"},
		{"wrong_ref", "ref_mismatch"}, {"wrong_commit", "commit_mismatch"},
		{"wrong_tree", "tree_mismatch"}, {"wrong_local_tree", "tree_mismatch"}, {"stale_local_refs", "stale_local_ref"},
		{"stale_local_refs_beta", "stale_local_ref"}, {"stale_local_refs_gamma", "stale_local_ref"},
		{"denied", "guard_denied"}, {"drift", "metadata_drift"},
		{"public", "V7"}, {"nested_receipt", "V7"}, {"aliased_outputs", "V7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, approved, blobs := root, targets, objects
			scenario := tc.name
			if scenario == "stale_local_refs" {
				scenario += "_alpha"
			}
			stale, isStale := strings.CutPrefix(scenario, "stale_local_refs_")
			if isStale || strings.HasSuffix(scenario, "_origin") {
				ws, approved, blobs = pilotWorkspace(t, git, scenario)
				if !slices.Equal(approved, targets) {
					t.Fatal("checkout challenge changed an approved identity or object")
				}
			}
			state := t.TempDir()
			t.Setenv("PILOT_CASE", state)
			t.Setenv("PILOT_VISIBILITY", "PRIVATE")
			log := filepath.Join(state, "events")
			pilotWrite(t, log, "", 0600)
			pins := slices.Clone(approved)
			if tc.name == "wrong_local_tree" {
				// Even matching selector and remote metadata cannot replace the
				// independent local commit-to-tree check.
				pins[0].Tree = pins[1].Tree
			}
			for i, target := range pins {
				path := filepath.Join(state, target.Checkout)
				pilotWrite(t, path+".pins", target.SHA+" "+blobs[target.Repo]+"\n", 0600)
				if tc.name == "wrong_name" && i == 0 {
					// Metadata changed owner, despite retaining the approved numeric ID.
					target.Repo = "synthetic-name-marker/alpha"
				}
				pilotWrite(t, path+".before", pilotMetadata(t, target.pilotPin), 0600)
				if tc.name == "drift" && i == 0 {
					target.ID = 7988
				}
				pilotWrite(t, path+".after", pilotMetadata(t, target.pilotPin), 0600)
			}
			batch := filepath.Join(ws, "private-"+tc.name)
			t.Setenv("PILOT_BATCH", batch)
			paths := []string{filepath.Join(batch, "pilot.json"), filepath.Join(batch, "pilot.md"), filepath.Join(batch, "receipt.json")}
			switch tc.name {
			case "reordered":
				slices.Reverse(pins)
			case "null":
				pins = nil
			case "empty":
				pins = pins[:0]
			case "short":
				pins = pins[:2]
			case "oversize":
				pins = append(pins, pilotTarget{pilotPin{"pilot-fixture/fourth", 7004, pins[0].Ref, pins[0].SHA, pins[0].Tree, "PRIVATE"}, "fourth", "approved"})
			case "duplicate":
				pins[1] = pins[0]
			case "duplicate_id":
				pins[1].ID = pins[0].ID
			case "same_checkout":
				pins[1].Checkout = pins[0].Checkout
			case "denied":
				pins[0].Guard = "denied"
			case "wrong_id":
				pins[0].ID = 7999
			case "wrong_ref":
				pins[0].Ref = "refs/heads/main"
			case "wrong_commit":
				pins[0].SHA = pins[1].SHA
			case "wrong_tree":
				pins[0].Tree = pins[1].Tree
			case "public":
				t.Setenv("PILOT_VISIBILITY", "PUBLIC")
			case "nested_receipt":
				paths[2] = filepath.Join(ws, "alpha", "receipt.json")
			case "aliased_outputs":
				paths[2] = paths[1]
			}
			raw := pilotJSON(t, pins)
			input := filepath.Join(state, "targets.json")
			pilotWrite(t, input, raw, 0600)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			code := runDepsScanCmd(ctx, []string{"--targets", input, "--out-receipt", paths[2], "--out-json", paths[0], "--out-md", paths[1], ws}, &stdout, &stderr)
			checkPilotPrivacy(t, stdout.Bytes(), stderr.Bytes())
			events, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			trace := string(events)
			if strings.Contains(trace, "unsupported") {
				t.Fatal("missing --targets support: option treated as workspace before selection")
			}
			// "Organization census unknown" is a valid coverage warning.
			for line := range strings.Lines(strings.ToLower(stderr.String() + "\n" + stdout.String())) {
				if strings.Contains(line, "option") || strings.Contains(line, "flag") || strings.Contains(line, "-targets") || strings.Contains(line, "-out-receipt") {
					for _, msg := range []string{"unknown", "unsupported", "unrecognized", "not defined", "invalid option", "invalid flag"} {
						if strings.Contains(line, msg) {
							t.Fatal("CLI did not recognize the bounded scan options")
						}
					}
				}
			}
			if ctx.Err() != nil || strings.Contains(trace, "forbidden") {
				t.Fatal("timeout, census or out-of-scope subprocess")
			}
			for _, p := range []string{"docs/DEPENDENCIES.json", "docs/DEPENDENCIES.md"} {
				if _, err := os.Lstat(filepath.Join(ws, p)); !os.IsNotExist(err) {
					t.Fatal("canonical output touched")
				}
			}
			if tc.diagnostic != "" {
				classified := slices.Contains(strings.Fields(stderr.String()), "code="+tc.diagnostic)
				if tc.diagnostic == "V7" {
					classified = code == 3 && strings.Contains(stderr.String(), "(V7 ")
				}
				if code == 0 || !classified {
					t.Errorf("expected a classified %s refusal, exit %d", tc.diagnostic, code)
				}
				for _, p := range paths {
					if _, err := os.Lstat(p); !os.IsNotExist(err) {
						t.Error("refused batch exposed output")
					}
				}
				if tc.name == "drift" {
					checkPilotOrder(t, trace, "alpha")
				}
				if isStale && (!strings.Contains(trace, stale+" before\n") || !strings.Contains(trace, "checked-"+stale+"-default-stale\n")) {
					t.Error("stale refusal requires both approved metadata and a local named ref check")
				}
				if tc.diagnostic == "identity_mismatch" && !strings.Contains(trace, "alpha before\n") {
					t.Error("identity refusal requires an independent repository observation")
				}
				if (tc.name == "foreign_origin" || tc.name == "ambiguous_origin") && !strings.Contains(trace, "checked-alpha-origins\n") {
					t.Error("origin refusal requires all effective fetch URLs")
				}
				if tc.name == "public" && !strings.Contains(trace, "visibility\n") {
					t.Error("public destination not checked")
				}
				if tc.name != "drift" && (strings.Contains(trace, "alpha ls-tree") || strings.Contains(trace, "alpha cat-file")) {
					t.Error("read refused target")
				}
				if (tc.diagnostic == "V7" || tc.diagnostic == "target_count" || tc.diagnostic == "duplicate_target" || isStale ||
					tc.diagnostic == "identity_mismatch" || tc.name == "foreign_origin" || tc.name == "ambiguous_origin") &&
					(strings.Contains(trace, " ls-tree") || strings.Contains(trace, " cat-file")) {
					t.Error("invalid batch reached source inspection")
				}
				return
			}
			if code != 0 || !strings.Contains(trace, "visibility\n") {
				t.Fatalf("explicit private scan not admitted, exit %d", code)
			}
			pair := checkPilotReceipt(t, paths, raw, trace, approved, blobs)
			if firstPair != [2]string{} && firstPair != pair {
				t.Error("reordering or an equivalent origin changed catalog or markdown")
			}
			firstPair = pair
		})
	}
}

func checkPilotPrivacy(t *testing.T, streams ...[]byte) {
	t.Helper()
	for _, marker := range []string{"decoy", "synthetic-body-marker", "synthetic-name-marker", "synthetic-origin-marker",
		"https://github.com/", "ssh://git@github.com/", "git@github.com:", os.Getenv("PILOT_ROOT"), os.Getenv("PILOT_CASE")} {
		for _, stream := range streams {
			if bytes.Contains(stream, []byte(marker)) {
				t.Fatal("unexpected source, remote or path disclosure")
			}
		}
	}
}

func checkPilotReceipt(t *testing.T, paths []string, raw, trace string, approved []pilotTarget, blobs map[string]string) [2]string {
	t.Helper()
	read := func(path string) []byte {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			t.Fatal("missing or non-private output")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		checkPilotPrivacy(t, b)
		return b
	}
	graph, md, receipt := read(paths[0]), read(paths[1]), read(paths[2])
	var r pilotReceipt
	if err := json.Unmarshal(receipt, &r); err != nil {
		t.Fatal(err)
	}
	if r.Input != pilotHash([]byte(raw)) || r.JSON != pilotHash(graph) || r.Markdown != pilotHash(md) {
		t.Fatal("receipt does not bind exact selector and output bytes")
	}
	if !r.Limited || r.Requested != 3 || r.Scanned != 3 || r.Incomplete == nil || *r.Incomplete != 0 || r.Excluded == nil || *r.Excluded != 0 || len(r.Targets) != 3 {
		t.Fatal("incorrect bounded coverage")
	}
	if !bytes.Contains(md, []byte("pilot.json")) || !bytes.Contains(md, []byte(r.JSON)) || !bytes.Contains(bytes.ToLower(md), []byte("limited coverage")) || bytes.Contains(md, []byte("docs/DEPENDENCIES.json")) {
		t.Fatal("missing limited coverage or wrong sibling reference")
	}
	var cat deps.Catalog
	// Normalize would hide missing evidence or collapse duplicate rows.
	if err := json.Unmarshal(graph, &cat); err != nil {
		t.Fatal(err)
	}
	if cat.SchemaVersion != deps.SchemaVersion || cat.Census.Status != "unknown" || cat.Census.Expected != nil || len(cat.Repos) != 3 || len(cat.Edges) != 3 || cat.Summary.ReposScanned != 3 || cat.Summary.ReposTotal != 3 {
		t.Fatal("bounded catalog counted as a census or incomplete fixture")
	}
	const provider = "example.invalid/library"
	if !deps.ReverseDeps(&cat, provider, deps.QueryOptions{}).CatalogIncomplete || !deps.CascadeOrder(&cat, provider, deps.QueryOptions{}).CatalogIncomplete {
		t.Fatal("query inferred global coverage")
	}
	for i, p := range approved {
		checkPilotOrder(t, trace, p.Checkout)
		counts := [3]int{}
		for _, item := range r.Targets {
			if item.Before == p.pilotPin && item.After == p.pilotPin && item.Status == "scanned" && len(item.Blobs) == 1 && item.Blobs["go.mod"] == blobs[p.Repo] {
				counts[0]++
			}
		}
		for _, row := range cat.Repos {
			if row.Repo == p.Repo && row.Status == deps.StatusScanned && row.SourceRef == p.Ref && row.SourceSHA == p.SHA && slices.Equal(row.ManifestsScanned, []string{"go.mod"}) {
				counts[1]++
			}
		}
		for _, e := range cat.Edges {
			if e.ConsumerRepo == p.Repo && e.ConsumerPath == "go.mod" && e.SourceRef == p.Ref && e.SourceSHA == p.SHA && e.Provider == provider && e.Version == fmt.Sprintf("v1.0.%d", i) && e.Kind == deps.KindGoModule && e.Scope == deps.ScopeRuntime && e.Provenance.Parser == "go.mod" {
				counts[2]++
			}
		}
		if counts != [3]int{1, 1, 1} {
			t.Errorf("target %d receipt/repo/edge matches %v", i, counts)
		}
	}
	return [2]string{pilotHash(graph), pilotHash(md)}
}

func checkPilotOrder(t *testing.T, trace, name string) {
	t.Helper()
	// A check for another checkout, or one performed after listing, is no proof.
	beforeListing, _, listed := strings.Cut(trace, name+" ls-tree\n")
	if !listed || !strings.Contains(beforeListing, "checked-"+name+"-default-matched\n") ||
		!strings.Contains(beforeListing, "checked-"+name+"-origins\n") {
		t.Errorf("missing per-target origin or matching default ref before listing %s", name)
	}
	var events []string
	for line := range strings.Lines(trace) {
		if strings.HasPrefix(line, name+" ") {
			events = append(events, strings.TrimSpace(strings.TrimPrefix(line, name+" ")))
		}
	}
	if !slices.Equal(events, []string{"before", "ls-tree", "cat-file", "after"}) {
		t.Errorf("expected metadata observations around pinned object reads for %s, got %v", name, events)
	}
}
