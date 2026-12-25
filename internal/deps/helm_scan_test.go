package deps

import (
	"bytes"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

func TestScanWorkspace_HelmTemplatesUnrendered(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()
	const manifest = "services:\n  app:\n    image: redis:7.4-alpine\n"
	const template = "{{- if .Values.enabled }}\nservices:\n  app:\n    image: {{ .Values.image }}\n{{- end }}"
	const chart = "apiVersion: v2\nname: fixture\nversion: 1.0.0\n"
	templates := map[string]string{
		"deploy/chart/templates/app.yaml":            template,
		"deploy/chart/templates/nested/compose.yaml": "services:\n  app:\n    image: private-template-only:1.0\n",
		"deploy/chart/templates/_helpers.tpl":        "{{ define \"SYNTHETIC_TEMPLATE_SOURCE_NOT_EMITTED\" }}{{ .Values.image }}{{ end }}",
		"deploy/chart/charts/sub/templates/job.yml":  template,
		"other/chart/templates/NOTES.txt":            "{{ .Values.image }}",
	}
	chartFiles := map[string]string{
		"deploy/chart/Chart.yaml":                    chart,
		"deploy/chart/charts/sub/Chart.yaml":         chart,
		"other/chart/Chart.yaml":                     chart,
		"deploy/chart/templates-extra/ordinary.yaml": manifest,
		"deploy/templates/ordinary.yaml":             manifest,
		"deploy/chart/ordinary.yaml":                 manifest,
	}
	maps.Copy(chartFiles, templates)
	chartSHA := initGitRepoWithFiles(t, filepath.Join(ws, "chart"), "https://github.com/GoCodeAlone/chart.git", chartFiles)
	plainSHA := initGitRepoWithFiles(t, filepath.Join(ws, "plain"), "https://github.com/GoCodeAlone/plain.git", map[string]string{
		"deploy/templates/ordinary.yaml": manifest,
	})
	incompleteSHA := initGitRepoWithFiles(t, filepath.Join(ws, "helpers-only"), "https://github.com/GoCodeAlone/helpers-only.git", map[string]string{
		"Chart.yaml":             chart,
		"templates/_helpers.tpl": "{{ define \"name\" }}{{ .Values.image }}{{ end }}",
	})
	census := scanner.OrgCensus{Organization: "GoCodeAlone", Expected: 3, Repos: []scanner.OrgRepo{
		{Name: "GoCodeAlone/chart", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: chartSHA},
		{Name: "GoCodeAlone/plain", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: plainSHA},
		{Name: "GoCodeAlone/helpers-only", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: incompleteSHA},
	}}
	cat, err := ScanWorkspace(ws, ScanOptions{Census: &census})
	if err != nil {
		t.Fatal(err)
	}
	if cat.Summary.ReposScanned != 1 || cat.Summary.ReposIncomplete != 2 || cat.Census.Dispositions["scanned"] != 1 || cat.Census.Dispositions["inaccessible_or_incomplete"] != 2 {
		t.Errorf("unrendered charts must remain incomplete: %+v %+v", cat.Summary, cat.Census)
	}
	var unrendered []string
	for _, iss := range cat.Issues {
		if iss.Code == "manifest_parse_error" {
			t.Errorf("Helm template incorrectly parsed as raw YAML: %s", iss.ConsumerPath)
		}
		if iss.Code == "helm_template_unrendered" {
			unrendered = append(unrendered, iss.ConsumerPath)
			if iss.Severity != SeverityWarning {
				t.Errorf("unexpected unrendered severity: %s", iss.Severity)
			}
		}
	}
	want := append(slices.Collect(maps.Keys(templates)), "templates/_helpers.tpl")
	slices.Sort(want)
	slices.Sort(unrendered)
	if !slices.Equal(unrendered, want) {
		t.Errorf("unrendered paths = %v, want %v", unrendered, want)
	}
	for _, r := range cat.Repos {
		for _, p := range want {
			if slices.Contains(r.ManifestsScanned, p) {
				t.Errorf("unrendered template falsely listed as scanned: %s", p)
			}
		}
	}
	var ordinaryEdges int
	for _, edge := range cat.Edges {
		if edge.Kind == KindOCIImage && edge.Provider == "redis" && edge.Version == "7.4-alpine" {
			ordinaryEdges++
		}
		if _, template := templates[edge.ConsumerPath]; template {
			t.Errorf("unrendered template emitted an apparent verified edge: %s", edge.ConsumerPath)
		}
	}
	if ordinaryEdges != 4 {
		t.Errorf("ordinary YAML edges = %d, want 4", ordinaryEdges)
	}
	if !ReverseDeps(cat, "redis", QueryOptions{}).CatalogIncomplete || !CascadeOrder(cat, "redis", QueryOptions{}).CatalogIncomplete {
		t.Error("unrendered template gaps must propagate to reverse and cascade queries")
	}
	var jsonOut, mdOut bytes.Buffer
	if err := WriteJSON(&jsonOut, cat); err != nil {
		t.Fatal(err)
	}
	if err := WriteMarkdown(&mdOut, cat); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{jsonOut.String(), mdOut.String()} {
		if !strings.Contains(out, "helm_template_unrendered") || !strings.Contains(out, "deploy/chart/templates/app.yaml") {
			t.Error("catalog serialization lost unrendered template disposition")
		}
		if strings.Contains(out, "SYNTHETIC_TEMPLATE_SOURCE_NOT_EMITTED") || strings.Contains(out, "private-template-only") {
			t.Error("unrendered template source leaked into catalog")
		}
	}
}
