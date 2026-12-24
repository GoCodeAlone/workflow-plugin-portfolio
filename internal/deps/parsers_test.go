package deps

import (
	"strings"
	"testing"
)

func TestParseGoMod_NestedVersionedAndReplaces(t *testing.T) {
	t.Parallel()
	goMod := `module github.com/GoCodeAlone/sample-app

go 1.26.4

require (
	github.com/GoCodeAlone/workflow v0.93.0
	github.com/GoCodeAlone/modular/modules/eventbus/v2 v2.12.2 // indirect
)

require github.com/GoCodeAlone/workflow-plugin-auth v0.5.1

replace (
	github.com/GoCodeAlone/workflow => ../workflow
	github.com/GoCodeAlone/modular v1.13.0 => github.com/GoCodeAlone/modular v1.13.4
)
`

	// Root go.mod -> runtime scope.
	edges, issues := ParseGoMod("GoCodeAlone/sample-app", "go.mod", "refs/heads/main", "1111111111111111111111111111111111111111", []byte(goMod))
	if len(issues) != 1 || issues[0].Code != "local_go_replace" {
		t.Fatalf("expected 1 local_go_replace issue, got %+v", issues)
	}

	var foundWorkflow, foundEventbus, foundLocalRep, foundModRep bool
	for _, e := range edges {
		switch {
		case e.Kind == KindGoModule && e.Provider == "github.com/GoCodeAlone/workflow":
			foundWorkflow = true
			if e.ProviderRepo != "GoCodeAlone/workflow" || e.Version != "v0.93.0" || e.Scope != ScopeRuntime || e.Provenance.Indirect {
				t.Errorf("unexpected workflow edge: %+v", e)
			}
		case e.Kind == KindGoModule && e.Provider == "github.com/GoCodeAlone/modular/modules/eventbus/v2":
			foundEventbus = true
			if e.ProviderRepo != "GoCodeAlone/modular" || !e.Provenance.Indirect {
				t.Errorf("unexpected versioned submodule edge: %+v", e)
			}
		case e.Kind == KindGoReplace && e.Provenance.LocalReplace:
			foundLocalRep = true
			if e.ProviderRepo != "GoCodeAlone/workflow" || e.Scope != ScopeUnverified {
				t.Errorf("unexpected local replace edge: %+v", e)
			}
		case e.Kind == KindGoReplace && !e.Provenance.LocalReplace:
			foundModRep = true
			if e.ProviderRepo != "GoCodeAlone/modular" || e.Version != "v1.13.4" || e.Scope != ScopeRuntime {
				t.Errorf("unexpected module replace edge: %+v", e)
			}
		}
	}
	if !foundWorkflow || !foundEventbus || !foundLocalRep || !foundModRep {
		t.Fatalf("missing expected edges: workflow=%v eventbus=%v localRep=%v modRep=%v (all=%+v)",
			foundWorkflow, foundEventbus, foundLocalRep, foundModRep, edges)
	}

	// Nested submodule go.mod -> nested_module scope.
	nestedEdges, _ := ParseGoMod("GoCodeAlone/sample-app", "sdk/v2/go.mod", "refs/heads/main", "1111111111111111111111111111111111111111", []byte("module m\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"))
	if len(nestedEdges) != 1 || nestedEdges[0].Scope != ScopeNestedModule {
		t.Fatalf("nested go.mod expected ScopeNestedModule, got %+v", nestedEdges)
	}

	// Example and historical paths preserve their distinct scopes.
	exEdges, _ := ParseGoMod("GoCodeAlone/sample-app", "examples/demo/go.mod", "refs/heads/main", "1111", []byte("module m\nrequire github.com/GoCodeAlone/workflow v0.90.0\n"))
	if len(exEdges) != 1 || exEdges[0].Scope != ScopeExample {
		t.Fatalf("example go.mod expected ScopeExample, got %+v", exEdges)
	}
	histEdges, _ := ParseGoMod("GoCodeAlone/sample-app", "legacy/old-app/go.mod", "refs/heads/main", "1111", []byte("module m\nrequire github.com/GoCodeAlone/workflow v0.10.0\n"))
	if len(histEdges) != 1 || histEdges[0].Scope != ScopeHistorical {
		t.Fatalf("legacy go.mod expected ScopeHistorical, got %+v", histEdges)
	}
}

func TestParseWfctlManifestAndLock_MismatchDetection(t *testing.T) {
	t.Parallel()
	manifestYAML := `version: 1
plugins:
  - name: workflow-plugin-digitalocean
    version: v2.2.0
    source: github.com/GoCodeAlone/workflow-plugin-digitalocean
  - name: workflow-plugin-auth
    version: v0.5.1
    source: github.com/GoCodeAlone/workflow-plugin-auth
  - name: workflow-plugin-floating
    version: latest
`
	lockYAML := `version: 1
source_manifest_sha256: 0000000000000000000000000000000000000000000000000000000000000000
plugins:
  workflow-plugin-digitalocean:
    version: v2.1.17
    source: github.com/GoCodeAlone/workflow-plugin-digitalocean
    platforms:
      linux-amd64:
        url: https://example.com/do.tar.gz
        sha256: abcdef0123456789
  workflow-plugin-extra:
    version: v1.0.0
    source: github.com/GoCodeAlone/workflow-plugin-extra
`
	mEdges, mIssues, parsedM := ParseWfctlManifest("GoCodeAlone/app", "wfctl.yaml", "refs/heads/main", "aaaa", []byte(manifestYAML))
	lEdges, lIssues, parsedL := ParseWfctlLockfile("GoCodeAlone/app", ".wfctl-lock.yaml", "refs/heads/main", "aaaa", []byte(lockYAML))
	if len(mEdges) != 3 || len(lEdges) != 2 {
		t.Fatalf("unexpected edge counts: manifest=%d lock=%d", len(mEdges), len(lEdges))
	}
	if len(lIssues) != 0 {
		t.Fatalf("unexpected lock parse issues: %+v", lIssues)
	}

	// Verify single-platform digest captured on lock edge.
	foundDigest := false
	for _, e := range lEdges {
		if e.ProviderRepo == "GoCodeAlone/workflow-plugin-digitalocean" && e.Digest == "sha256:abcdef0123456789" {
			foundDigest = true
		}
	}
	if !foundDigest {
		t.Errorf("expected sha256 platform digest on digitalocean lock edge: %+v", lEdges)
	}

	// Verify unpinned "latest" flagged unverified.
	foundUnverified := false
	for _, e := range mEdges {
		if e.Provider == "GoCodeAlone/workflow-plugin-floating" && e.Scope == ScopeUnverified {
			foundUnverified = true
		}
	}
	if !foundUnverified || len(mIssues) != 1 || mIssues[0].Code != "unverified_plugin_version" {
		t.Errorf("expected unverified_plugin_version for latest plugin, edges=%+v issues=%+v", mEdges, mIssues)
	}

	pairIssues := ReconcileWfctlPair("GoCodeAlone/app", parsedM, parsedL)
	codes := make(map[string]bool)
	for _, iss := range pairIssues {
		codes[iss.Code] = true
	}
	for _, want := range []string{
		"wfctl_lock_manifest_sha_mismatch",
		"wfctl_lock_version_mismatch",
		"wfctl_lock_missing_plugin",
		"wfctl_lock_extra_plugin",
	} {
		if !codes[want] {
			t.Errorf("missing expected lock reconciliation issue %q; got %+v", want, pairIssues)
		}
	}
}

func TestParseGitHubWorkflow_ActionsCLIPinsAndContainers(t *testing.T) {
	t.Parallel()
	wfYAML := `name: Deploy
jobs:
  reusable:
    uses: GoCodeAlone/shared-workflows/.github/workflows/build.yml@v2.0.0
  deploy:
    runs-on: ubuntu-latest
    container:
      image: ghcr.io/gocodealone/runner-base:v1.2.0@sha256:112233
    services:
      postgres:
        image: postgres:16-alpine
    steps:
      - uses: actions/checkout@df4cb1c069e1874edd31b4311f1884172cec0e10
      - uses: ./local-action
      - uses: GoCodeAlone/setup-wfctl@v1
        with:
          version: v0.14.2
          token: ${{ secrets.SUPER_SECRET_TOKEN }}
      - uses: actions/setup-go@v5
        with:
          go-version: '1.26.4'
      - name: Install tool
        run: go install github.com/GoCodeAlone/workflow/cmd/wfctl@v0.93.0
`
	edges, issues := ParseGitHubWorkflow("GoCodeAlone/workflow-dnd", ".github/workflows/deploy.yml", "refs/heads/master", "bbbb", []byte(wfYAML))
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %+v", issues)
	}

	// Ensure secret token reference never leaked into any field.
	for _, e := range edges {
		if strings.Contains(e.Provider, "SUPER_SECRET") || strings.Contains(e.Version, "SUPER_SECRET") || strings.Contains(e.Provenance.Note, "SUPER_SECRET") {
			t.Fatalf("secret leaked into edge: %+v", e)
		}
		if e.Scope != ScopeToolCI {
			t.Errorf("expected tool_ci scope on workflow edge, got %+v", e)
		}
	}

	var foundCheckoutSHA, foundSetupWfctlPin, foundReusable, foundContainerDigest, foundGoInstall bool
	for _, e := range edges {
		switch {
		case e.Kind == KindGitHubAction && e.Provider == "actions/checkout" && e.Digest == "df4cb1c069e1874edd31b4311f1884172cec0e10":
			foundCheckoutSHA = true
		case e.Kind == KindCLIPin && e.ProviderRepo == "GoCodeAlone/workflow" && e.Version == "v0.14.2":
			foundSetupWfctlPin = true
		case e.Kind == KindGitHubAction && e.ProviderRepo == "GoCodeAlone/shared-workflows" && e.Version == "v2.0.0":
			foundReusable = true
		case e.Kind == KindOCIImage && e.Provider == "ghcr.io/gocodealone/runner-base" && e.Digest == "sha256:112233":
			foundContainerDigest = true
		case e.Kind == KindCLIPin && e.Provider == "github.com/GoCodeAlone/workflow/cmd/wfctl" && e.Version == "v0.93.0":
			foundGoInstall = true
		}
	}
	if !foundCheckoutSHA || !foundSetupWfctlPin || !foundReusable || !foundContainerDigest || !foundGoInstall {
		t.Fatalf("missing expected workflow edges: checkout=%v setupWfctl=%v reusable=%v container=%v goInstall=%v\nall=%+v",
			foundCheckoutSHA, foundSetupWfctlPin, foundReusable, foundContainerDigest, foundGoInstall, edges)
	}
}

func TestParseDockerfileAndIaCManifest(t *testing.T) {
	t.Parallel()
	df := `ARG BASE_VER=3.21
ARG GH_TOKEN=should_never_be_cached
FROM alpine:${BASE_VER} AS fetcher
FROM golang:1.26.3-alpine@sha256:91eda9776261207ea25fd06b5b7fed8d397dd2c0a283e77f2ab6e91bfa71079d AS builder
FROM builder AS second
FROM scratch
FROM localhost:5000/internal/app:v2.0.1@sha256:deadbeef
FROM myreg/app:${UNRESOLVED_TAG}
`
	dfEdges, dfIssues := ParseDockerfile("GoCodeAlone/bmw", "Dockerfile", "refs/heads/main", "cccc", []byte(df))
	if len(dfEdges) != 4 {
		t.Fatalf("expected 4 OCI edges (ignoring build stage & scratch), got %d: %+v", len(dfEdges), dfEdges)
	}
	if len(dfIssues) != 1 || dfIssues[0].Code != "unverified_oci_ref" {
		t.Fatalf("expected 1 unverified_oci_ref issue, got %+v", dfIssues)
	}
	if dfEdges[0].Provider != "alpine" || dfEdges[0].Version != "3.21" {
		t.Errorf("ARG default substitution failed: %+v", dfEdges[0])
	}
	if dfEdges[2].Provider != "localhost:5000/internal/app" || dfEdges[2].Version != "v2.0.1" || dfEdges[2].Digest != "sha256:deadbeef" {
		t.Errorf("registry:port parsing failed: %+v", dfEdges[2])
	}
	if dfEdges[3].Scope != ScopeUnverified {
		t.Errorf("unresolved ARG image must be ScopeUnverified, got %+v", dfEdges[3])
	}

	iacYAML := `environments:
  staging:
    provider: digitalocean
modules:
  - name: do-provider
    type: iac.provider
    config:
      provider: digitalocean
  - name: iac-state
    type: iac.state
    config:
      backend: spaces
      secretKey: SUPER_SECRET_VALUE
services:
  cache:
    image: redis:7.4-alpine
`
	iacEdges, iacIssues := ParseIaCManifest("GoCodeAlone/workflow-dnd", "infra.yaml", "refs/heads/master", "dddd", []byte(iacYAML))
	if len(iacIssues) != 0 {
		t.Fatalf("unexpected IaC parse issues: %+v", iacIssues)
	}
	var foundDO, foundSpaces, foundRedis bool
	for _, e := range iacEdges {
		if strings.Contains(e.Provider, "SUPER_SECRET") || strings.Contains(e.Version, "SUPER_SECRET") {
			t.Fatalf("secret leaked in IaC edge: %+v", e)
		}
		if e.Kind == KindIaCProvider && e.Provider == "iac.provider:digitalocean" && e.ProviderRepo == "GoCodeAlone/workflow-plugin-digitalocean" {
			foundDO = true
		}
		if e.Kind == KindIaCStateBackend && e.Provider == "iac.state:spaces" {
			foundSpaces = true
		}
		if e.Kind == KindOCIImage && e.Provider == "redis" && e.Version == "7.4-alpine" {
			foundRedis = true
		}
	}
	if !foundDO || !foundSpaces || !foundRedis {
		t.Fatalf("missing expected IaC edges: do=%v spaces=%v redis=%v (all=%+v)", foundDO, foundSpaces, foundRedis, iacEdges)
	}
}

func TestSemverConstraintsAndMinEngineMismatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		actual     string
		constraint string
		want       bool
	}{
		{"v0.93.0", ">=0.86.1", true},
		{"v0.14.2", ">=0.86.1", false},
		{"v1.5.0", "^1.2.0", true},
		{"v2.0.0", "^1.2.0", false},
		{"v1.2.9", "~1.2.3", true},
		{"v1.3.0", "~1.2.3", false},
		{"v0.93.0", ">=0.86.1, <1.0.0", true},
		{"v1.0.0-rc.1", ">=1.0.0", false},
	}
	for _, tc := range cases {
		got, err := SatisfiesConstraint(tc.actual, tc.constraint)
		if err != nil {
			t.Fatalf("SatisfiesConstraint(%q, %q) err: %v", tc.actual, tc.constraint, err)
		}
		if got != tc.want {
			t.Errorf("SatisfiesConstraint(%q, %q) = %v, want %v", tc.actual, tc.constraint, got, tc.want)
		}
	}

	edges := []Edge{
		{
			ConsumerRepo: "GoCodeAlone/workflow-dnd",
			ConsumerPath: ".github/workflows/deploy.yml",
			Provider:     "github.com/GoCodeAlone/workflow/cmd/wfctl",
			ProviderRepo: "GoCodeAlone/workflow",
			Version:      "v0.14.2",
			Kind:         KindCLIPin,
			Scope:        ScopeToolCI,
		},
		{
			ConsumerRepo: "GoCodeAlone/workflow-dnd",
			ConsumerPath: "wfctl.yaml",
			Provider:     "GoCodeAlone/workflow-plugin-digitalocean",
			ProviderRepo: "GoCodeAlone/workflow-plugin-digitalocean",
			Version:      "v2.2.0",
			Kind:         KindWfctlPlugin,
			Scope:        ScopeRuntime,
		},
	}
	issues := CheckMinEngineMismatches("GoCodeAlone/workflow-dnd", edges, map[string]string{
		"GoCodeAlone/workflow-plugin-digitalocean": "0.86.1",
	})
	if len(issues) != 1 || issues[0].Code != "min_engine_mismatch" {
		t.Fatalf("expected 1 min_engine_mismatch issue, got %+v", issues)
	}
}
