package catalog

import (
	"bytes"
	"strings"
	"testing"
)

func TestGitHubRemotePrivacyAndProviderIdentity(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{"https://user:INVENTED_TOKEN@github.com/AcmeLab/engine.git", "AcmeLab/engine"},
		{"git@github.com:AcmeLab/engine.git", "AcmeLab/engine"},
		{"ssh://git@github.com/AcmeLab/engine", "AcmeLab/engine"},
		{"https://github.com/AcmeLab/engine.git?token=INVENTED_TOKEN", ""},
		{"https://github.com/AcmeLab/engine.git#INVENTED_TOKEN", ""},
		{"https://example.invalid/AcmeLab/engine.git", ""},
		{"https://github.com.example.invalid/AcmeLab/engine.git", ""},
		{"https://github.com:8443/AcmeLab/engine.git", ""},
		{"https://github.com/AcmeLab/../engine.git", ""},
		{"https://github.com/AcmeLab/%65ngine.git", ""},
		{"AcmeLab/engine", ""},
		{"file:///INVENTED_TOKEN/engine", ""},
		{"ext::INVENTED_TOKEN", ""},
	} {
		if got := GitHubRemoteIdentity(tc.raw); got != tc.want {
			t.Errorf("identity mismatch for synthetic fixture %q: %q want %q", tc.raw, got, tc.want)
		}
	}
	if key := NormalizeRepo("https://example.invalid/AcmeLab/engine.git"); key != "" {
		t.Fatalf("foreign provider aliased to %q", key)
	}
	if LocalCheckoutName("/workspace/Engine") == LocalCheckoutName("/workspace/engine") {
		t.Fatal("case-only local checkout names merged")
	}
}

func TestWriteCatalogDoesNotPersistRawRemote(t *testing.T) {
	var b bytes.Buffer
	rows := []Project{
		{Repo: "AcmeLab/engine", Scan: ScanFacts{Remote: "https://user:INVENTED_TOKEN@github.com/AcmeLab/engine.git"}},
		{Repo: "AcmeLab/other", Scan: ScanFacts{Remote: "https://example.invalid/AcmeLab/other.git?token=INVENTED_TOKEN"}},
	}
	if err := WriteCatalog(&b, rows, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "INVENTED_TOKEN") || strings.Contains(b.String(), "example.invalid") ||
		!strings.Contains(b.String(), "- remote: https://github.com/AcmeLab/engine") {
		t.Fatal("unsafe or missing report remote identity")
	}
	b.Reset()
	if err := WriteCatalog(&b, []Project{{Repo: "https://user:INVENTED_TOKEN@github.com/AcmeLab/engine"}}, nil); err == nil || b.Len() != 0 || strings.Contains(err.Error(), "INVENTED_TOKEN") {
		t.Fatal("ambiguous legacy heading was not refused without output")
	}
}
