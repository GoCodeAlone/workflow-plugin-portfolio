package deps

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	wfconfig "github.com/GoCodeAlone/workflow/config"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

var (
	hexSHA40Re   = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	goInstallRe  = regexp.MustCompile(`go\s+install\s+(github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._/-]+)@([A-Za-z0-9._+-]+)`)
	dockerArgRe  = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?`)
	dynamicRefRe = regexp.MustCompile(`\$\{\{.*?\}\}|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?`)
	iacIdentRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// strictScalarString returns (trimmed, true) ONLY when v is an actual string
// scalar (never formatting arbitrary YAML maps/slices via %v, which could leak
// embedded secret tokens into edges or error messages).
func strictScalarString(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// knownIaCProviderRepos maps canonical IaC provider names to their GoCodeAlone
// plugin repositories when statically identifiable.
var knownIaCProviderRepos = map[string]string{
	"digitalocean": "GoCodeAlone/workflow-plugin-digitalocean",
	"aws":          "GoCodeAlone/workflow-plugin-aws",
	"gcp":          "GoCodeAlone/workflow-plugin-gcp",
	"azure":        "GoCodeAlone/workflow-plugin-azure",
	"cloudflare":   "GoCodeAlone/workflow-plugin-cloudflare",
	"kubernetes":   "GoCodeAlone/workflow-plugin-kubernetes",
	"k8s":          "GoCodeAlone/workflow-plugin-kubernetes",
}

// ClassifyScope classifies a repo-relative POSIX path into an EdgeScope,
// preserving historical and example distinctions ahead of defaultScope.
func ClassifyScope(relPath string, defaultScope EdgeScope) EdgeScope {
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(relPath, "\\", "/")), "./")
	segments := strings.Split(strings.ToLower(clean), "/")
	for _, seg := range segments {
		switch seg {
		case "legacy", "deprecated", "old", "historical", "archive", "archived", "obsolete":
			return ScopeHistorical
		}
	}
	for _, seg := range segments {
		switch seg {
		case "example", "examples", "testdata", "fixture", "fixtures", "sample", "samples", "demo", "demos":
			return ScopeExample
		}
	}
	return defaultScope
}

// ParseGoMod deterministically extracts go_module and go_replace edges from a
// go.mod file (root or nested submodule).
func ParseGoMod(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue) {
	defaultScope := ScopeRuntime
	if relPath != "go.mod" {
		defaultScope = ScopeNestedModule
	}
	scope := ClassifyScope(relPath, defaultScope)

	var edges []Edge
	var issues []Issue

	var block string // "", "require", "replace"
	lines := strings.Split(string(data), "\n")
	for idx, rawLine := range lines {
		lineNum := idx + 1
		comment := ""
		code := rawLine
		if ci := strings.Index(rawLine, "//"); ci >= 0 {
			comment = strings.TrimSpace(rawLine[ci+2:])
			code = rawLine[:ci]
		}
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		if code == ")" {
			block = ""
			continue
		}

		// Detect block opens.
		if strings.HasPrefix(code, "require") && strings.HasSuffix(code, "(") {
			block = "require"
			continue
		}
		if strings.HasPrefix(code, "replace") && strings.HasSuffix(code, "(") {
			block = "replace"
			continue
		}

		// Single-line directives.
		switch {
		case block == "require":
			if e, ok := parseGoModRequireLine(consumerRepo, relPath, sourceRef, sourceSHA, scope, code, comment, lineNum); ok {
				edges = append(edges, e)
			}
		case block == "replace":
			if e, iss, ok := parseGoModReplaceLine(consumerRepo, relPath, sourceRef, sourceSHA, scope, code, lineNum); ok {
				edges = append(edges, e)
				if iss != nil {
					issues = append(issues, *iss)
				}
			}
		case strings.HasPrefix(code, "require "):
			rest := strings.TrimSpace(strings.TrimPrefix(code, "require "))
			if e, ok := parseGoModRequireLine(consumerRepo, relPath, sourceRef, sourceSHA, scope, rest, comment, lineNum); ok {
				edges = append(edges, e)
			}
		case strings.HasPrefix(code, "replace "):
			rest := strings.TrimSpace(strings.TrimPrefix(code, "replace "))
			if e, iss, ok := parseGoModReplaceLine(consumerRepo, relPath, sourceRef, sourceSHA, scope, rest, lineNum); ok {
				edges = append(edges, e)
				if iss != nil {
					issues = append(issues, *iss)
				}
			}
		case strings.HasPrefix(code, "go "):
			ver := strings.TrimSpace(strings.TrimPrefix(code, "go "))
			if ver != "" {
				edges = append(edges, Edge{
					ConsumerRepo: consumerRepo,
					ConsumerPath: relPath,
					SourceRef:    sourceRef,
					SourceSHA:    sourceSHA,
					Provider:     "go",
					Version:      ver,
					Kind:         KindCLIPin,
					Scope:        scope,
					Provenance: Provenance{
						Parser: "go.mod",
						Field:  fmt.Sprintf("go@L%d", lineNum),
					},
				})
			}
		}
	}
	return edges, issues
}

func parseGoModRequireLine(consumerRepo, relPath, sourceRef, sourceSHA string, scope EdgeScope, body, comment string, lineNum int) (Edge, bool) {
	fields := splitGoModFields(body)
	if len(fields) < 2 {
		return Edge{}, false
	}
	modPath := unquoteGoModToken(fields[0])
	ver := unquoteGoModToken(fields[1])
	if modPath == "" || ver == "" {
		return Edge{}, false
	}
	indirect := strings.Contains(strings.ToLower(comment), "indirect")
	fieldName := fmt.Sprintf("require@L%d", lineNum)
	if indirect {
		fieldName = fmt.Sprintf("require(indirect)@L%d", lineNum)
	}
	return Edge{
		ConsumerRepo: consumerRepo,
		ConsumerPath: relPath,
		SourceRef:    sourceRef,
		SourceSHA:    sourceSHA,
		Provider:     modPath,
		ProviderRepo: NormalizeGitHubProviderRepo(modPath),
		Version:      ver,
		Kind:         KindGoModule,
		Scope:        scope,
		Provenance: Provenance{
			Parser:   "go.mod",
			Field:    fieldName,
			Indirect: indirect,
		},
	}, true
}

func parseGoModReplaceLine(consumerRepo, relPath, sourceRef, sourceSHA string, scope EdgeScope, body string, lineNum int) (Edge, *Issue, bool) {
	parts := strings.SplitN(body, "=>", 2)
	if len(parts) != 2 {
		return Edge{}, nil, false
	}
	left := splitGoModFields(strings.TrimSpace(parts[0]))
	right := splitGoModFields(strings.TrimSpace(parts[1]))
	if len(left) < 1 || len(right) < 1 {
		return Edge{}, nil, false
	}
	oldMod := unquoteGoModToken(left[0])
	oldVer := ""
	if len(left) >= 2 {
		oldVer = unquoteGoModToken(left[1])
	}
	newTarget := unquoteGoModToken(right[0])
	newVer := ""
	if len(right) >= 2 {
		newVer = unquoteGoModToken(right[1])
	}
	local := isLocalPath(newTarget)

	edgeScope := scope
	var iss *Issue
	if local {
		// Local path replaces are non-hermetic overrides unless inside an example/historical fixture.
		if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
			edgeScope = ScopeUnverified
		}
		iss = &Issue{
			Severity:     SeverityWarning,
			Code:         "local_go_replace",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      fmt.Sprintf("local go.mod replace directive for %s -> %s", oldMod, newTarget),
		}
	}

	provider := newTarget
	providerRepo := NormalizeGitHubProviderRepo(newTarget)
	if local {
		// Keep the replaced module as provider identity so reverse lookups on
		// the upstream module still surface that this consumer overrides it locally.
		provider = oldMod
		providerRepo = NormalizeGitHubProviderRepo(oldMod)
	}
	replaceDesc := fmt.Sprintf("%s => %s", oldMod, newTarget)
	if oldVer != "" {
		replaceDesc = fmt.Sprintf("%s@%s => %s", oldMod, oldVer, newTarget)
	}
	if newVer != "" {
		replaceDesc += "@" + newVer
	}

	return Edge{
		ConsumerRepo: consumerRepo,
		ConsumerPath: relPath,
		SourceRef:    sourceRef,
		SourceSHA:    sourceSHA,
		Provider:     provider,
		ProviderRepo: providerRepo,
		Version:      newVer,
		Kind:         KindGoReplace,
		Scope:        edgeScope,
		Provenance: Provenance{
			Parser:        "go.mod",
			Field:         fmt.Sprintf("replace@L%d", lineNum),
			ReplaceTarget: replaceDesc,
			LocalReplace:  local,
		},
	}, iss, true
}

func isLocalPath(p string) bool {
	return strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") || p == "." || p == ".."
}

func splitGoModFields(s string) []string {
	var fields []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '`' {
			inQuote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' {
			if cur.Len() > 0 {
				fields = append(fields, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		fields = append(fields, cur.String())
	}
	return fields
}

func unquoteGoModToken(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '`' && s[len(s)-1] == '`')) {
		return s[1 : len(s)-1]
	}
	return s
}

// wfctlManifestDoc mirrors the extra optional fields of wfctl.yaml alongside
// workflow/config.WfctlManifest.
type wfctlManifestDoc struct {
	Version          int    `yaml:"version"`
	MinEngineVersion string `yaml:"minEngineVersion"`
	Engine           struct {
		Version string `yaml:"version"`
	} `yaml:"engine"`
	Plugins []struct {
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
		Source  string `yaml:"source"`
	} `yaml:"plugins"`
}

// ParsedWfctlManifest keeps structured fields for canonical lockfile reconciliation.
type ParsedWfctlManifest struct {
	RelPath          string
	Config           *wfconfig.WfctlManifest
	MinEngineVersion string
	Plugins          map[string]string // normalized plugin name -> version
}

// ParsedWfctlLockfile keeps structured fields for canonical lockfile reconciliation.
type ParsedWfctlLockfile struct {
	RelPath string
	Config  *wfconfig.WfctlLockfile
	Plugins map[string]string // normalized plugin name -> version
}

// ParseWfctlManifest parses a wfctl.yaml project manifest using workflow/config's
// canonical manifest schema so provenance checks align with wfctl.
func ParseWfctlManifest(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue, *ParsedWfctlManifest) {
	scope := ClassifyScope(relPath, ScopeRuntime)
	var doc wfctlManifestDoc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, []Issue{{
			Severity:     SeverityError,
			Code:         "manifest_parse_error",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      "invalid YAML syntax in wfctl.yaml",
		}}, nil
	}
	var canonical wfconfig.WfctlManifest
	if err := yaml.Unmarshal(data, &canonical); err != nil {
		return nil, []Issue{{
			Severity:     SeverityError,
			Code:         "manifest_parse_error",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      "invalid canonical wfctl.yaml schema",
		}}, nil
	}

	parsed := &ParsedWfctlManifest{
		RelPath:          relPath,
		Config:           &canonical,
		MinEngineVersion: strings.TrimSpace(doc.MinEngineVersion),
		Plugins:          make(map[string]string, len(doc.Plugins)),
	}
	if parsed.MinEngineVersion == "" {
		parsed.MinEngineVersion = strings.TrimSpace(doc.Engine.Version)
	}

	var edges []Edge
	var issues []Issue

	if parsed.MinEngineVersion != "" {
		edges = append(edges, Edge{
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			SourceRef:    sourceRef,
			SourceSHA:    sourceSHA,
			Provider:     "github.com/GoCodeAlone/workflow",
			ProviderRepo: "GoCodeAlone/workflow",
			Version:      parsed.MinEngineVersion,
			Kind:         KindPluginMinEngine,
			Scope:        scope,
			Provenance: Provenance{
				Parser: "wfctl.yaml",
				Field:  "minEngineVersion",
			},
		})
	}

	for i, p := range doc.Plugins {
		name := strings.TrimSpace(p.Name)
		ver := strings.TrimSpace(p.Version)
		src := SanitizeRef(strings.TrimSpace(p.Source))
		if name == "" {
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "ambiguous_plugin_entry",
				ConsumerRepo: consumerRepo,
				ConsumerPath: relPath,
				Message:      fmt.Sprintf("plugins[%d] has empty name", i),
			})
			continue
		}
		parsed.Plugins[name] = ver
		providerRepo := inferPluginProviderRepo(name, src)
		provider := providerRepo
		edgeScope := scope
		if provider == "" {
			provider = name
			if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
				edgeScope = ScopeUnverified
			}
		}
		if ver == "" || strings.EqualFold(ver, "latest") || dynamicRefRe.MatchString(ver) {
			if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
				edgeScope = ScopeUnverified
			}
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "unverified_plugin_version",
				ConsumerRepo: consumerRepo,
				ConsumerPath: relPath,
				Message:      fmt.Sprintf("plugin %q has unpinned or dynamic version", name),
			})
		}
		edges = append(edges, Edge{
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			SourceRef:    sourceRef,
			SourceSHA:    sourceSHA,
			Provider:     provider,
			ProviderRepo: providerRepo,
			Version:      ver,
			Kind:         KindWfctlPlugin,
			Scope:        edgeScope,
			Provenance: Provenance{
				Parser: "wfctl.yaml",
				Field:  fmt.Sprintf("plugins[%s]", name),
			},
		})
	}
	return edges, issues, parsed
}

var legacyRepoRE = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+)*/[A-Za-z0-9_.-]+$`)
var legacyPluginNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
var legacyDigestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// A legacy repository identifies one checkout, never a module subpath.
func legacyLockRepository(raw string) string {
	// SanitizeRef removes URL suffixes, but leaves bare owner/repo strings alone.
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	// Check the literal checkout path before URL parsing can decode escapes
	// or identity normalization can change the spelling of either segment.
	checkout := strings.TrimPrefix(raw, "github.com/")
	if _, remote, ok := strings.Cut(raw, "://"); ok {
		_, checkout, _ = strings.Cut(remote, "/")
	} else if remote, ok := strings.CutPrefix(raw, "git@github.com:"); ok {
		checkout = remote
	}
	checkout = strings.TrimSuffix(checkout, ".git")
	if raw != strings.TrimSpace(raw) || !legacyRepoRE.MatchString(checkout) || path.Clean(checkout) != checkout {
		return ""
	}
	ref := SanitizeRef(raw)
	if strings.HasPrefix(ref, "github.com/") {
		ref = "https://" + ref
	} else if !strings.Contains(ref, ":") {
		ref = "https://github.com/" + ref
	}
	return GitHubCheckoutIdentity(ref)
}

// ParseWfctlLockfile uses workflow/config for reconciliation and platform
// archives. Older wfctl CLI locks instead record a repository and binary SHA.
func ParseWfctlLockfile(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue, *ParsedWfctlLockfile) {
	scope := ClassifyScope(relPath, ScopeRuntime)
	var canonical wfconfig.WfctlLockfile
	// wfctl selects the canonical format only for a positive integer.
	// Decode the discriminator separately: yaml.v3 accepts null and
	// coerces floating-point numbers when decoding into an int.
	var legacy struct {
		Version yaml.Node                       `yaml:"version"`
		Plugins map[string]map[string]yaml.Node `yaml:"plugins"`
	}
	err := yaml.Unmarshal(data, &canonical)
	if err == nil {
		err = yaml.Unmarshal(data, &legacy)
	}
	if err != nil || canonical.Version < 0 || (legacy.Version.Kind != 0 &&
		(legacy.Version.Kind != yaml.ScalarNode || legacy.Version.ShortTag() != "!!int")) {
		return nil, []Issue{{
			Severity:     SeverityError,
			Code:         "manifest_parse_error",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      "invalid YAML or version in .wfctl-lock.yaml",
		}}, nil
	}

	parsed := &ParsedWfctlLockfile{
		RelPath: relPath,
		Config:  &canonical,
		Plugins: make(map[string]string, len(canonical.Plugins)),
	}

	names := make([]string, 0, len(canonical.Plugins))
	for name := range canonical.Plugins {
		names = append(names, name)
	}
	sort.Strings(names)

	var edges []Edge
	var issues []Issue
	for _, name := range names {
		p := canonical.Plugins[name]
		ver := strings.TrimSpace(p.Version)
		var providerRepo, note string
		fields := legacy.Plugins[name]
		repository, explicit := fields["repository"]
		hasSource := strings.TrimSpace(p.Source) != "" || len(p.Platforms) != 0
		if explicit || (canonical.Version == 0 && !hasSource) {
			// The repository field belongs only to legacy entries. Even null
			// or empty canonical fields make this a mixed, ambiguous record.
			_, sourcePresent := fields["source"]
			_, platformsPresent := fields["platforms"]
			if canonical.Version == 0 && !sourcePresent && !platformsPresent &&
				repository.Kind == yaml.ScalarNode && repository.ShortTag() == "!!str" {
				providerRepo = legacyLockRepository(repository.Value)
			}
			// x/mod accepts shortened v1 and v1.2. A release pin needs all three components.
			if providerRepo == "" || !legacyPluginNameRE.MatchString(name) ||
				strings.Count(ver, ".") < 2 || !semver.IsValid("v"+strings.TrimPrefix(ver, "v")) ||
				(p.SHA256 != "" && !legacyDigestRE.MatchString(normalizeSHA256Digest(p.SHA256))) {
				// Keep rejected input out of both views used by paired diagnostics.
				delete(canonical.Plugins, name)
				issues = append(issues, Issue{
					Severity:     SeverityError,
					Code:         "wfctl_lock_unresolved_plugin",
					ConsumerRepo: consumerRepo,
					ConsumerPath: relPath,
					Message:      "missing, ambiguous or invalid legacy plugin pin",
				})
				continue
			}
			if p.SHA256 != "" {
				note = "installed binary SHA-256"
			}
		} else {
			providerRepo = inferPluginProviderRepo(name, SanitizeRef(p.Source))
		}
		parsed.Plugins[name] = ver
		provider := providerRepo
		edgeScope := scope
		if provider == "" {
			provider = name
			if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
				edgeScope = ScopeUnverified
			}
		}

		if len(p.Platforms) > 0 {
			platKeys := make([]string, 0, len(p.Platforms))
			for k := range p.Platforms {
				platKeys = append(platKeys, k)
			}
			sort.Strings(platKeys)
			for _, pk := range platKeys {
				plat := p.Platforms[pk]
				digest := normalizeSHA256Digest(plat.SHA256)
				edges = append(edges, Edge{
					ConsumerRepo: consumerRepo,
					ConsumerPath: relPath,
					SourceRef:    sourceRef,
					SourceSHA:    sourceSHA,
					Provider:     provider,
					ProviderRepo: providerRepo,
					Version:      ver,
					Digest:       digest,
					Kind:         KindWfctlLock,
					Scope:        edgeScope,
					Provenance: Provenance{
						Parser: ".wfctl-lock.yaml",
						Field:  fmt.Sprintf("plugins.%s.platforms.%s", name, pk),
						Note:   "platform=" + pk,
					},
				})
			}
			continue
		}

		digest := normalizeSHA256Digest(p.SHA256)
		edges = append(edges, Edge{
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			SourceRef:    sourceRef,
			SourceSHA:    sourceSHA,
			Provider:     provider,
			ProviderRepo: providerRepo,
			Version:      ver,
			Digest:       digest,
			Kind:         KindWfctlLock,
			Scope:        edgeScope,
			Provenance: Provenance{
				Parser: ".wfctl-lock.yaml",
				Field:  fmt.Sprintf("plugins.%s", name),
				Note:   note,
			},
		})
	}
	return edges, issues, parsed
}

func normalizeSHA256Digest(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	return "sha256:" + strings.TrimPrefix(s, "sha256:")
}

// ReconcileWfctlPair checks a paired wfctl.yaml and .wfctl-lock.yaml in the
// same directory using workflow/config's canonical ValidateWfctlLockfileProvenance
// plus per-plugin version/set parity checks.
func ReconcileWfctlPair(consumerRepo string, manifest *ParsedWfctlManifest, lock *ParsedWfctlLockfile) []Issue {
	if manifest == nil || lock == nil {
		return nil
	}
	var issues []Issue
	if manifest.Config != nil && lock.Config != nil {
		if err := wfconfig.ValidateWfctlLockfileProvenance(manifest.Config, lock.Config); err != nil {
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "wfctl_lock_manifest_sha_mismatch",
				ConsumerRepo: consumerRepo,
				ConsumerPath: lock.RelPath,
				Message:      fmt.Sprintf("canonical lockfile provenance check failed for %s: %v", lock.RelPath, err),
			})
		}
	}
	allNames := make(map[string]struct{}, len(manifest.Plugins)+len(lock.Plugins))
	for k := range manifest.Plugins {
		allNames[k] = struct{}{}
	}
	for k := range lock.Plugins {
		allNames[k] = struct{}{}
	}
	sorted := make([]string, 0, len(allNames))
	for k := range allNames {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	for _, name := range sorted {
		mVer, inManifest := manifest.Plugins[name]
		lVer, inLock := lock.Plugins[name]
		switch {
		case inManifest && !inLock:
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "wfctl_lock_missing_plugin",
				ConsumerRepo: consumerRepo,
				ConsumerPath: lock.RelPath,
				Message:      fmt.Sprintf("plugin %q (%s) declared in %s is missing from %s", name, mVer, manifest.RelPath, lock.RelPath),
			})
		case !inManifest && inLock:
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "wfctl_lock_extra_plugin",
				ConsumerRepo: consumerRepo,
				ConsumerPath: lock.RelPath,
				Message:      fmt.Sprintf("plugin %q (%s) present in %s is absent from %s", name, lVer, lock.RelPath, manifest.RelPath),
			})
		case normalizeVerForCompare(mVer) != normalizeVerForCompare(lVer):
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "wfctl_lock_version_mismatch",
				ConsumerRepo: consumerRepo,
				ConsumerPath: lock.RelPath,
				Message:      fmt.Sprintf("plugin %q version mismatch: %s pins %q while %s locks %q", name, manifest.RelPath, mVer, lock.RelPath, lVer),
			})
		}
	}
	return issues
}

func normalizeVerForCompare(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

func inferPluginProviderRepo(name, source string) string {
	if repo := NormalizeGitHubProviderRepo(source); repo != "" {
		return repo
	}
	return ResolveShortProviderRepo(name)
}

// pluginJSONDoc captures the dependency-relevant fields of plugin.json.
type pluginJSONDoc struct {
	Name             string `json:"name"`
	Version          string `json:"version"`
	MinEngineVersion string `json:"minEngineVersion"`
	Dependencies     []struct {
		Name       string `json:"name"`
		Constraint string `json:"constraint"`
	} `json:"dependencies"`
}

// ParsePluginJSON extracts minEngineVersion and plugin dependency constraints
// from a plugin.json file.
func ParsePluginJSON(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue, string) {
	scope := ClassifyScope(relPath, ScopeRuntime)
	var doc pluginJSONDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, []Issue{{
			Severity:     SeverityError,
			Code:         "manifest_parse_error",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      "invalid JSON syntax in plugin.json",
		}}, ""
	}
	var edges []Edge
	var issues []Issue
	minEng := strings.TrimSpace(doc.MinEngineVersion)
	if minEng != "" {
		constraint := ">=" + strings.TrimPrefix(minEng, "v")
		if _, err := ParseSemver(minEng); err != nil {
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "invalid_min_engine_version",
				ConsumerRepo: consumerRepo,
				ConsumerPath: relPath,
				Message:      fmt.Sprintf("plugin.json minEngineVersion %q is not a valid semver", minEng),
			})
		}
		edges = append(edges, Edge{
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			SourceRef:    sourceRef,
			SourceSHA:    sourceSHA,
			Provider:     "github.com/GoCodeAlone/workflow",
			ProviderRepo: "GoCodeAlone/workflow",
			Version:      constraint,
			Kind:         KindPluginMinEngine,
			Scope:        scope,
			Provenance: Provenance{
				Parser:            "plugin.json",
				Field:             "minEngineVersion",
				VersionConstraint: constraint,
			},
		})
	}
	for _, dep := range doc.Dependencies {
		depName := strings.TrimSpace(dep.Name)
		constraint := strings.TrimSpace(dep.Constraint)
		if depName == "" {
			continue
		}
		provRepo := inferPluginProviderRepo(depName, "")
		prov := provRepo
		if prov == "" {
			prov = depName
		}
		edges = append(edges, Edge{
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			SourceRef:    sourceRef,
			SourceSHA:    sourceSHA,
			Provider:     prov,
			ProviderRepo: provRepo,
			Version:      constraint,
			Kind:         KindPluginDependency,
			Scope:        scope,
			Provenance: Provenance{
				Parser:            "plugin.json",
				Field:             fmt.Sprintf("dependencies[%s]", depName),
				VersionConstraint: constraint,
			},
		})
	}
	return edges, issues, minEng
}

// ParseWorkflowVersionFile parses a .github/workflow-version single-line pin file.
func ParseWorkflowVersionFile(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue) {
	scope := ClassifyScope(relPath, ScopeRuntime)
	ver := strings.TrimSpace(string(data))
	if idx := strings.IndexByte(ver, '\n'); idx >= 0 {
		ver = strings.TrimSpace(ver[:idx])
	}
	if ver == "" {
		return nil, nil
	}
	var issues []Issue
	if strings.EqualFold(ver, "latest") || dynamicRefRe.MatchString(ver) {
		if scope != ScopeExample && scope != ScopeHistorical {
			scope = ScopeUnverified
		}
		issues = append(issues, Issue{
			Severity:     SeverityWarning,
			Code:         "unverified_cli_pin",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      fmt.Sprintf("unpinned workflow-version %q", ver),
		})
	}
	return []Edge{{
		ConsumerRepo: consumerRepo,
		ConsumerPath: relPath,
		SourceRef:    sourceRef,
		SourceSHA:    sourceSHA,
		Provider:     "github.com/GoCodeAlone/workflow",
		ProviderRepo: "GoCodeAlone/workflow",
		Version:      ver,
		Kind:         KindCLIPin,
		Scope:        scope,
		Provenance: Provenance{
			Parser: "workflow-version",
			Field:  "line1",
		},
	}}, issues
}

// githubWorkflowDoc models only the dependency-relevant subset of a GitHub Actions workflow.
// Secrets and env blocks are intentionally omitted so credentials can never be parsed or emitted.
type githubWorkflowDoc struct {
	Jobs map[string]struct {
		Uses      string    `yaml:"uses"`
		Container yaml.Node `yaml:"container"`
		Services  map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
		Steps []struct {
			Uses string         `yaml:"uses"`
			With map[string]any `yaml:"with"`
			Run  string         `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// ParseGitHubWorkflow extracts GitHub Actions, reusable workflows, CLI pins
// (setup-wfctl, setup-go, static go install), and job container/service OCI images.
func ParseGitHubWorkflow(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue) {
	scope := ClassifyScope(relPath, ScopeToolCI)
	var doc githubWorkflowDoc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, []Issue{{
			Severity:     SeverityError,
			Code:         "manifest_parse_error",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      "invalid YAML syntax in GitHub workflow file",
		}}
	}

	jobIDs := make([]string, 0, len(doc.Jobs))
	for id := range doc.Jobs {
		jobIDs = append(jobIDs, id)
	}
	sort.Strings(jobIDs)

	var edges []Edge
	var issues []Issue
	for _, jobID := range jobIDs {
		job := doc.Jobs[jobID]
		if uses := strings.TrimSpace(job.Uses); uses != "" {
			if e, iss, ok := parseActionUses(consumerRepo, relPath, sourceRef, sourceSHA, scope, uses, fmt.Sprintf("jobs.%s.uses", jobID)); ok {
				edges = append(edges, e)
				if iss != nil {
					issues = append(issues, *iss)
				}
			}
		}
		if img := extractContainerImage(&job.Container); img != "" {
			e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, img, "github-workflow", fmt.Sprintf("jobs.%s.container", jobID))
			edges = append(edges, e)
			if iss != nil {
				issues = append(issues, *iss)
			}
		}
		svcNames := make([]string, 0, len(job.Services))
		for name := range job.Services {
			svcNames = append(svcNames, name)
		}
		sort.Strings(svcNames)
		for _, svcName := range svcNames {
			if img := strings.TrimSpace(job.Services[svcName].Image); img != "" {
				e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, img, "github-workflow", fmt.Sprintf("jobs.%s.services.%s.image", jobID, svcName))
				edges = append(edges, e)
				if iss != nil {
					issues = append(issues, *iss)
				}
			}
		}

		for idx, step := range job.Steps {
			uses := strings.TrimSpace(step.Uses)
			if uses != "" {
				if e, iss, ok := parseActionUses(consumerRepo, relPath, sourceRef, sourceSHA, scope, uses, fmt.Sprintf("jobs.%s.steps[%d].uses", jobID, idx)); ok {
					edges = append(edges, e)
					if iss != nil {
						issues = append(issues, *iss)
					}
				}
				// Extract known CLI version pins from action inputs (never reading token/secret inputs).
				actionBase := strings.SplitN(uses, "@", 2)[0]
				if strings.EqualFold(actionBase, "GoCodeAlone/setup-wfctl") {
					if rawVer, ok := step.With["version"]; ok {
						if ver, okStr := strictScalarString(rawVer); okStr && ver != "" {
							pinScope := scope
							if strings.EqualFold(ver, "latest") || dynamicRefRe.MatchString(ver) {
								if pinScope != ScopeExample && pinScope != ScopeHistorical {
									pinScope = ScopeUnverified
								}
								issues = append(issues, Issue{
									Severity:     SeverityWarning,
									Code:         "unverified_cli_pin",
									ConsumerRepo: consumerRepo,
									ConsumerPath: relPath,
									Message:      fmt.Sprintf("jobs.%s.steps[%d] setup-wfctl uses unpinned or dynamic version", jobID, idx),
								})
							}
							edges = append(edges, Edge{
								ConsumerRepo: consumerRepo,
								ConsumerPath: relPath,
								SourceRef:    sourceRef,
								SourceSHA:    sourceSHA,
								Provider:     "github.com/GoCodeAlone/workflow/cmd/wfctl",
								ProviderRepo: "GoCodeAlone/workflow",
								Version:      ver,
								Kind:         KindCLIPin,
								Scope:        pinScope,
								Provenance: Provenance{
									Parser: "github-workflow",
									Field:  fmt.Sprintf("jobs.%s.steps[%d].with.version", jobID, idx),
								},
							})
						}
					}
				} else if strings.EqualFold(actionBase, "actions/setup-go") {
					if rawVer, ok := step.With["go-version"]; ok {
						if ver, okStr := strictScalarString(rawVer); okStr && ver != "" && !dynamicRefRe.MatchString(ver) {
							edges = append(edges, Edge{
								ConsumerRepo: consumerRepo,
								ConsumerPath: relPath,
								SourceRef:    sourceRef,
								SourceSHA:    sourceSHA,
								Provider:     "go",
								Version:      ver,
								Kind:         KindCLIPin,
								Scope:        scope,
								Provenance: Provenance{
									Parser: "github-workflow",
									Field:  fmt.Sprintf("jobs.%s.steps[%d].with.go-version", jobID, idx),
								},
							})
						}
					}
				}
			}

			// Conservative static `go install github.com/...@version` detection in run blocks.
			if step.Run != "" {
				for _, m := range goInstallRe.FindAllStringSubmatch(step.Run, -1) {
					modTarget, ver := m[1], m[2]
					pinScope := scope
					if strings.EqualFold(ver, "latest") {
						if pinScope != ScopeExample && pinScope != ScopeHistorical {
							pinScope = ScopeUnverified
						}
					}
					edges = append(edges, Edge{
						ConsumerRepo: consumerRepo,
						ConsumerPath: relPath,
						SourceRef:    sourceRef,
						SourceSHA:    sourceSHA,
						Provider:     modTarget,
						ProviderRepo: NormalizeGitHubProviderRepo(modTarget),
						Version:      ver,
						Kind:         KindCLIPin,
						Scope:        pinScope,
						Provenance: Provenance{
							Parser: "github-workflow",
							Field:  fmt.Sprintf("jobs.%s.steps[%d].run(go-install)", jobID, idx),
						},
					})
				}
			}
		}
	}
	return edges, issues
}

func extractContainerImage(node *yaml.Node) string {
	if node == nil || node.Kind == 0 {
		return ""
	}
	switch node.Kind {
	case yaml.ScalarNode:
		return strings.TrimSpace(node.Value)
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "image" {
				return strings.TrimSpace(node.Content[i+1].Value)
			}
		}
	}
	return ""
}

func parseActionUses(consumerRepo, relPath, sourceRef, sourceSHA string, scope EdgeScope, uses, field string) (Edge, *Issue, bool) {
	if strings.HasPrefix(uses, "./") || strings.HasPrefix(uses, "../") {
		return Edge{}, nil, false // repo-local action
	}
	if strings.HasPrefix(uses, "docker://") {
		img := strings.TrimPrefix(uses, "docker://")
		e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, img, "github-workflow", field)
		return e, iss, true
	}
	parts := strings.SplitN(uses, "@", 2)
	actionPath := strings.TrimSpace(parts[0])
	ref := ""
	if len(parts) == 2 {
		ref = strings.TrimSpace(parts[1])
	}
	if actionPath == "" {
		return Edge{}, nil, false
	}
	edgeScope := scope
	var iss *Issue
	if ref == "" || dynamicRefRe.MatchString(uses) {
		if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
			edgeScope = ScopeUnverified
		}
		iss = &Issue{
			Severity:     SeverityWarning,
			Code:         "unverified_action_ref",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      fmt.Sprintf("%s uses unpinned or dynamic action ref %q", field, uses),
		}
	}
	digest := ""
	if hexSHA40Re.MatchString(ref) {
		digest = ref
	}
	return Edge{
		ConsumerRepo: consumerRepo,
		ConsumerPath: relPath,
		SourceRef:    sourceRef,
		SourceSHA:    sourceSHA,
		Provider:     actionPath,
		ProviderRepo: NormalizeGitHubProviderRepo(actionPath),
		Version:      ref,
		Digest:       digest,
		Kind:         KindGitHubAction,
		Scope:        edgeScope,
		Provenance: Provenance{
			Parser: "github-workflow",
			Field:  field,
		},
	}, iss, true
}

// ParseDockerfile extracts FROM OCI base image references (including tags and
// sha256 digests) while ignoring build-stage aliases and `scratch`.
func ParseDockerfile(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue) {
	scope := ClassifyScope(relPath, ScopeRuntime)
	args := make(map[string]string)
	stages := make(map[string]bool)

	var edges []Edge
	var issues []Issue

	lines := strings.Split(string(data), "\n")
	for idx, rawLine := range lines {
		lineNum := idx + 1
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		upper := strings.ToUpper(line)
		if strings.HasPrefix(upper, "ARG ") {
			rest := strings.TrimSpace(line[4:])
			if eq := strings.IndexByte(rest, '='); eq > 0 {
				k := strings.TrimSpace(rest[:eq])
				v := strings.Trim(strings.TrimSpace(rest[eq+1:]), `"'`)
				// Only cache literal non-secret-looking defaults (skip token/secret/key ARGs).
				lowerK := strings.ToLower(k)
				if !strings.Contains(lowerK, "token") && !strings.Contains(lowerK, "secret") && !strings.Contains(lowerK, "password") && !strings.Contains(lowerK, "key") {
					args[k] = v
				}
			}
			continue
		}
		if !strings.HasPrefix(upper, "FROM ") {
			continue
		}
		tokens := strings.Fields(line[5:])
		var imgToken string
		var stageName string
		for i := 0; i < len(tokens); i++ {
			tok := tokens[i]
			if strings.HasPrefix(tok, "--") {
				continue
			}
			if imgToken == "" {
				imgToken = tok
				continue
			}
			if strings.EqualFold(tok, "AS") && i+1 < len(tokens) {
				stageName = strings.ToLower(tokens[i+1])
				break
			}
		}
		if stageName != "" {
			stages[stageName] = true
		}
		if imgToken == "" || strings.EqualFold(imgToken, "scratch") || stages[strings.ToLower(imgToken)] {
			continue
		}
		// Resolve literal ARG defaults where available.
		resolved := dockerArgRe.ReplaceAllStringFunc(imgToken, func(m string) string {
			sub := dockerArgRe.FindStringSubmatch(m)
			if len(sub) == 2 {
				if val, ok := args[sub[1]]; ok && val != "" {
					return val
				}
			}
			return m
		})
		e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, resolved, "dockerfile", fmt.Sprintf("FROM@L%d", lineNum))
		edges = append(edges, e)
		if iss != nil {
			issues = append(issues, *iss)
		}
	}
	return edges, issues
}

func parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA string, scope EdgeScope, rawImg, parser, field string) (Edge, *Issue) {
	img := SanitizeRef(strings.TrimSpace(rawImg))
	edgeScope := scope
	var iss *Issue
	if img == "" {
		if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
			edgeScope = ScopeUnverified
		}
		iss = &Issue{
			Severity: SeverityWarning, Code: "unverified_oci_ref",
			ConsumerRepo: consumerRepo, ConsumerPath: relPath,
			Message: fmt.Sprintf("%s contains an empty or invalid image reference (discarded)", field),
		}
	} else if dynamicRefRe.MatchString(img) {
		if edgeScope != ScopeExample && edgeScope != ScopeHistorical {
			edgeScope = ScopeUnverified
		}
		iss = &Issue{
			Severity:     SeverityWarning,
			Code:         "unverified_oci_ref",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      fmt.Sprintf("%s contains unresolved variable in image reference %q", field, img),
		}
	}

	namePart := img
	digest := ""
	if at := strings.IndexByte(namePart, '@'); at >= 0 {
		digest = strings.TrimSpace(namePart[at+1:])
		namePart = namePart[:at]
	}
	tag := ""
	// Only treat ':' after the last '/' as a tag separator (so registry:5000/repo stays intact).
	lastSlash := strings.LastIndexByte(namePart, '/')
	lastColon := strings.LastIndexByte(namePart, ':')
	if lastColon > lastSlash {
		tag = strings.TrimSpace(namePart[lastColon+1:])
		namePart = namePart[:lastColon]
	}

	provRepo := ""
	if strings.HasPrefix(strings.ToLower(namePart), "ghcr.io/") {
		rest := namePart[len("ghcr.io/"):]
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			provRepo = parts[0] + "/" + parts[1]
		}
	}

	return Edge{
		ConsumerRepo: consumerRepo,
		ConsumerPath: relPath,
		SourceRef:    sourceRef,
		SourceSHA:    sourceSHA,
		Provider:     namePart,
		ProviderRepo: provRepo,
		Version:      tag,
		Digest:       digest,
		Kind:         KindOCIImage,
		Scope:        edgeScope,
		Provenance: Provenance{
			Parser: parser,
			Field:  field,
		},
	}, iss
}

// iacManifestDoc models the statically identifiable dependency subset of
// Workflow / IaC / Compose YAML files (never reading secrets or env values).
type iacManifestDoc struct {
	Modules []struct {
		Name   string         `yaml:"name"`
		Type   string         `yaml:"type"`
		Config map[string]any `yaml:"config"`
	} `yaml:"modules"`
	Environments map[string]struct {
		Provider string `yaml:"provider"`
	} `yaml:"environments"`
	CI struct {
		Build struct {
			Containers []struct {
				Name  string `yaml:"name"`
				Image string `yaml:"image"`
			} `yaml:"containers"`
		} `yaml:"build"`
		Deploy struct {
			Environments map[string]struct {
				Provider string `yaml:"provider"`
			} `yaml:"environments"`
		} `yaml:"deploy"`
	} `yaml:"ci"`
	Services map[string]struct {
		Image string `yaml:"image"`
	} `yaml:"services"`
}

// ParseIaCManifest extracts static IaC provider, state backend, and container
// image dependencies from Workflow/IaC/Compose YAML manifests.
func ParseIaCManifest(consumerRepo, relPath, sourceRef, sourceSHA string, data []byte) ([]Edge, []Issue) {
	scope := ClassifyScope(relPath, ScopeRuntime)
	var doc iacManifestDoc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, []Issue{{
			Severity:     SeverityError,
			Code:         "manifest_parse_error",
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			Message:      "invalid YAML syntax in IaC/compose manifest",
		}}
	}

	var edges []Edge
	var issues []Issue

	emitProvider := func(providerName, field string) {
		p := strings.ToLower(strings.TrimSpace(providerName))
		if p == "" {
			return
		}
		if !iacIdentRe.MatchString(p) {
			issues = append(issues, Issue{
				Severity:     SeverityWarning,
				Code:         "invalid_iac_field",
				ConsumerRepo: consumerRepo,
				ConsumerPath: relPath,
				Message:      fmt.Sprintf("%s contains invalid or dynamic provider identifier", field),
			})
			return
		}
		provRepo := knownIaCProviderRepos[p]
		edgeScope := scope
		if provRepo == "" && edgeScope != ScopeExample && edgeScope != ScopeHistorical {
			edgeScope = ScopeUnverified
		}
		edges = append(edges, Edge{
			ConsumerRepo: consumerRepo,
			ConsumerPath: relPath,
			SourceRef:    sourceRef,
			SourceSHA:    sourceSHA,
			Provider:     "iac.provider:" + p,
			ProviderRepo: provRepo,
			Kind:         KindIaCProvider,
			Scope:        edgeScope,
			Provenance: Provenance{
				Parser: "iac-manifest",
				Field:  field,
			},
		})
	}

	for _, mod := range doc.Modules {
		switch strings.TrimSpace(mod.Type) {
		case "iac.provider":
			if raw, ok := mod.Config["provider"]; ok {
				if val, okStr := strictScalarString(raw); okStr {
					emitProvider(val, fmt.Sprintf("modules[%s].config.provider", mod.Name))
				} else {
					issues = append(issues, Issue{
						Severity:     SeverityWarning,
						Code:         "invalid_iac_field",
						ConsumerRepo: consumerRepo,
						ConsumerPath: relPath,
						Message:      fmt.Sprintf("modules[%s].config.provider is not a scalar string", mod.Name),
					})
				}
			}
		case "iac.state":
			if raw, ok := mod.Config["backend"]; ok {
				val, okStr := strictScalarString(raw)
				if !okStr {
					issues = append(issues, Issue{
						Severity:     SeverityWarning,
						Code:         "invalid_iac_field",
						ConsumerRepo: consumerRepo,
						ConsumerPath: relPath,
						Message:      fmt.Sprintf("modules[%s].config.backend is not a scalar string", mod.Name),
					})
				} else {
					backend := strings.ToLower(val)
					if backend != "" && !iacIdentRe.MatchString(backend) {
						issues = append(issues, Issue{
							Severity:     SeverityWarning,
							Code:         "invalid_iac_field",
							ConsumerRepo: consumerRepo,
							ConsumerPath: relPath,
							Message:      fmt.Sprintf("modules[%s].config.backend contains invalid backend identifier", mod.Name),
						})
					} else if backend != "" {
						edges = append(edges, Edge{
							ConsumerRepo: consumerRepo,
							ConsumerPath: relPath,
							SourceRef:    sourceRef,
							SourceSHA:    sourceSHA,
							Provider:     "iac.state:" + backend,
							Kind:         KindIaCStateBackend,
							Scope:        scope,
							Provenance: Provenance{
								Parser: "iac-manifest",
								Field:  fmt.Sprintf("modules[%s].config.backend", mod.Name),
							},
						})
					}
				}
			}
		}
		if rawImg, ok := mod.Config["image"]; ok {
			if img, okStr := strictScalarString(rawImg); okStr && img != "" {
				e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, img, "iac-manifest", fmt.Sprintf("modules[%s].config.image", mod.Name))
				edges = append(edges, e)
				if iss != nil {
					issues = append(issues, *iss)
				}
			} else if !okStr && rawImg != nil {
				issues = append(issues, Issue{
					Severity:     SeverityWarning,
					Code:         "invalid_iac_field",
					ConsumerRepo: consumerRepo,
					ConsumerPath: relPath,
					Message:      fmt.Sprintf("modules[%s].config.image is not a scalar string", mod.Name),
				})
			}
		}
	}

	envNames := make([]string, 0, len(doc.Environments))
	for k := range doc.Environments {
		envNames = append(envNames, k)
	}
	sort.Strings(envNames)
	for _, envName := range envNames {
		emitProvider(doc.Environments[envName].Provider, fmt.Sprintf("environments.%s.provider", envName))
	}

	deployEnvNames := make([]string, 0, len(doc.CI.Deploy.Environments))
	for k := range doc.CI.Deploy.Environments {
		deployEnvNames = append(deployEnvNames, k)
	}
	sort.Strings(deployEnvNames)
	for _, envName := range deployEnvNames {
		emitProvider(doc.CI.Deploy.Environments[envName].Provider, fmt.Sprintf("ci.deploy.environments.%s.provider", envName))
	}

	for _, c := range doc.CI.Build.Containers {
		if img := strings.TrimSpace(c.Image); img != "" {
			e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, img, "iac-manifest", fmt.Sprintf("ci.build.containers[%s].image", c.Name))
			edges = append(edges, e)
			if iss != nil {
				issues = append(issues, *iss)
			}
		}
	}

	svcNames := make([]string, 0, len(doc.Services))
	for k := range doc.Services {
		svcNames = append(svcNames, k)
	}
	sort.Strings(svcNames)
	for _, svcName := range svcNames {
		if img := strings.TrimSpace(doc.Services[svcName].Image); img != "" {
			e, iss := parseOCIImageRef(consumerRepo, relPath, sourceRef, sourceSHA, scope, img, "iac-manifest", fmt.Sprintf("services.%s.image", svcName))
			edges = append(edges, e)
			if iss != nil {
				issues = append(issues, *iss)
			}
		}
	}

	return edges, issues
}

// CheckMinEngineMismatches cross-checks pinned GoCodeAlone/workflow versions in
// a consumer repo (go.mod, setup-wfctl, .github/workflow-version) against any
// required minimum engine versions (local plugin.json or registry plugin entries).
func CheckMinEngineMismatches(consumerRepo string, repoEdges []Edge, registryMinEngine map[string]string) []Issue {
	type pin struct {
		path string
		ver  string
		sv   Semver
	}
	var workflowPins []pin
	type req struct {
		path   string
		source string
		minVer string
		minSV  Semver
	}
	var minReqs []req

	for _, e := range repoEdges {
		if e.Scope == ScopeExample || e.Scope == ScopeHistorical || e.Scope == ScopeUnverified {
			continue
		}
		if e.ProviderRepo == "GoCodeAlone/workflow" && (e.Kind == KindGoModule || e.Kind == KindCLIPin) {
			if sv, err := ParseSemver(e.Version); err == nil {
				workflowPins = append(workflowPins, pin{path: e.ConsumerPath, ver: e.Version, sv: sv})
			}
		}
		if e.Kind == KindPluginMinEngine && e.ProviderRepo == "GoCodeAlone/workflow" {
			rawMin := strings.TrimPrefix(strings.TrimSpace(e.Version), ">=")
			if sv, err := ParseSemver(rawMin); err == nil {
				minReqs = append(minReqs, req{path: e.ConsumerPath, source: e.ConsumerPath, minVer: rawMin, minSV: sv})
			}
		}
		if (e.Kind == KindWfctlPlugin || e.Kind == KindWfctlLock) && registryMinEngine != nil {
			if minEng, ok := registryMinEngine[e.ProviderRepo]; ok && minEng != "" {
				if sv, err := ParseSemver(minEng); err == nil {
					minReqs = append(minReqs, req{path: e.ConsumerPath, source: fmt.Sprintf("registry(%s)", e.ProviderRepo), minVer: minEng, minSV: sv})
				}
			}
		}
	}

	var issues []Issue
	for _, p := range workflowPins {
		for _, r := range minReqs {
			if CompareSemver(p.sv, r.minSV) < 0 {
				issues = append(issues, Issue{
					Severity:     SeverityWarning,
					Code:         "min_engine_mismatch",
					ConsumerRepo: consumerRepo,
					ConsumerPath: p.path,
					Message:      fmt.Sprintf("pinned workflow/wfctl version %s (%s) is below required minEngineVersion %s (%s)", p.ver, p.path, r.minVer, r.source),
				})
			}
		}
	}
	return issues
}
