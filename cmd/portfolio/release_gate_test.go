package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func releaseGateScript(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("../../scripts/verify-portfolio-dispatch.sh")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReleaseNativeArtifactGate(t *testing.T) {
	script := releaseGateScript(t)
	good := `#!/bin/sh
[ "$1" = --wfctl-cli ] && [ "$2" = portfolio ] || exit 1
case "$3" in
scan) echo 'portfolio scan <workspace-root>';;
deps) echo 'portfolio deps scan <workspace-root>';;
status) test -f "$4/docs/PORTFOLIO.md" || exit 1; echo 'portfolio status: 0 project(s)';;
*) exit 1;;
esac
`
	cases := []struct {
		name, mode string
		want       bool
	}{
		{"selected native", "valid", true}, {"missing native", "empty", false}, {"duplicate native", "duplicate", false},
		{"malformed inventory", "malformed", false}, {"wrong architecture", "wrong-arch", false}, {"wrong name", "wrong-name", false},
		{"missing path", "missing", false}, {"outside dist", "outside", false}, {"symlink binary", "symlink", false},
		{"invalid dispatch output", "bad-output", false}, {"non-executable", "not-executable", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dist := filepath.Join(root, "dist")
			if err := os.Mkdir(dist, 0700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(dist, "portfolio")
			body := good
			mode := os.FileMode(0700)
			if tc.mode == "bad-output" {
				body = "#!/bin/sh\nexit 0\n"
			}
			if tc.mode == "not-executable" {
				mode = 0600
			}
			if err := os.WriteFile(binary, []byte(body), mode); err != nil {
				t.Fatal(err)
			}
			art := map[string]string{"type": "Binary", "name": "portfolio", "goos": runtime.GOOS, "goarch": runtime.GOARCH, "path": binary}
			rows := []map[string]string{art}
			switch tc.mode {
			case "empty":
				rows = nil
			case "duplicate":
				rows = append(rows, art)
			case "wrong-arch":
				art["goarch"] = "wrong"
			case "wrong-name":
				art["name"] = "portfolio-other"
			case "missing":
				art["path"] = filepath.Join(dist, "missing", "portfolio")
			case "outside":
				p := filepath.Join(root, "portfolio")
				if err := os.WriteFile(p, []byte(good), 0700); err != nil {
					t.Fatal(err)
				}
				art["path"] = p
			case "symlink":
				p := filepath.Join(dist, "alias")
				if err := os.Symlink(binary, p); err != nil {
					t.Fatal(err)
				}
				art["path"] = p
			}
			data, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mode == "empty" {
				data = []byte("[]")
			}
			if tc.mode == "malformed" {
				data = []byte("{")
			}
			idx := filepath.Join(dist, "artifacts.json")
			if err = os.WriteFile(idx, data, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script, "--artifacts", idx)
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.want {
				t.Fatalf("native artifact selection: want success=%t, err=%v, output=%s", tc.want, err, out)
			}
		})
	}
	// A GoReleaser native post-build hook must actually probe the binary before
	// publishing; cross targets are not executed on the release runner.
	root := t.TempDir()
	binary := filepath.Join(root, "portfolio")
	if err := os.WriteFile(binary, []byte(good), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, target, path string
		want               bool
	}{
		{"native", runtime.GOOS + "_" + runtime.GOARCH, binary, true},
		{"native-missing", runtime.GOOS + "_" + runtime.GOARCH + "_v1", filepath.Join(root, "missing"), false},
		{"cross-target", "other_arch", filepath.Join(root, "missing"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Command("bash", script, "--build-target", tc.target, tc.path).CombinedOutput()
			if (err == nil) != tc.want {
				t.Fatalf("hook: want success=%t, %v %s", tc.want, err, out)
			}
		})
	}
}

func TestReleaseGateWiring(t *testing.T) {
	data, err := os.ReadFile("../../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Builds []struct {
			ID, Main, Binary      string
			GOOS, GOARCH, Targets []string
			Ignore                []map[string]any
			Hooks                 struct{ Post []string }
		}
	}
	if err = yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Builds) != 1 {
		t.Fatal("expected one portfolio build matrix")
	}
	b := cfg.Builds[0]
	if b.ID != "workflow-plugin-portfolio" || b.Main != "./cmd/portfolio" || b.Binary != "portfolio" || !slices.Contains(b.GOOS, "linux") || !slices.Contains(b.GOARCH, "amd64") || !slices.Contains(b.GOARCH, "arm64") || len(b.Targets) != 0 || len(b.Ignore) != 0 {
		t.Fatalf("native release matrix missing: %+v", b)
	}
	want := `bash scripts/verify-portfolio-dispatch.sh --build-target "{{ .Target }}" "{{ .Path }}"`
	if !slices.Contains(b.Hooks.Post, want) {
		t.Fatalf("missing actual native pre-publish build hook: %s", want)
	}
	if _, err := os.Stat(releaseGateScript(t)); err != nil {
		t.Fatal(err)
	}
}
