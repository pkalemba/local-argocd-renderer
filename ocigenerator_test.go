package renderer

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The generator pulls from the registry when the artifact is not mocked, and a
// matrix can template its revision from the sibling generator — here one
// artifact version per environment. Each artifact is resolved once.
func TestOCIGeneratorFromRegistry(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "builds/versions")
	registry.push(t, "1.0.0", map[string]string{"teams/a/config.yaml": "image: app:1.0.0\n", "teams/b/config.yaml": "image: app:1.0.0-b\n"})
	registry.push(t, "2.0.0", map[string]string{"teams/a/config.yaml": "image: app:2.0.0\n"})

	appSet := fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: versions
spec:
  goTemplate: true
  goTemplateOptions: ["missingkey=error"]
  generators:
    - matrix:
        generators:
          - list:
              elements:
                - env: prod
                  version: 1.0.0
                - env: staging
                  version: 2.0.0
                - env: dr
                  version: 1.0.0
          - oci:
              repoURL: %s
              revision: '{{ .version }}'
              files:
                - path: teams/*/config.yaml
              values:
                owner: platform
  template:
    metadata:
      name: '{{ .env }}-{{ .path.basename }}-{{ .values.owner }}'
      annotations:
        image: '{{ .image }}'
    spec:
      project: default
      source:
        repoURL: https://github.com/myorg/gitops
        path: examples/directory/input
      destination:
        server: https://kubernetes.default.svc
        namespace: '{{ .env }}'
`, registry.repoURL())

	parsed, err := parseApplicationSet([]byte(appSet))
	if err != nil {
		t.Fatalf("parseApplicationSet failed: %v", err)
	}

	apps, _, err := GenerateApplications(parsed, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true})
	if err != nil {
		t.Fatalf("GenerateApplications failed: %v", err)
	}

	var got []string
	for _, app := range apps {
		got = append(got, app.Name+"="+app.Annotations["image"])
	}
	slices.Sort(got)

	want := []string{"dr-a-platform=app:1.0.0", "dr-b-platform=app:1.0.0-b", "prod-a-platform=app:1.0.0", "prod-b-platform=app:1.0.0-b", "staging-a-platform=app:2.0.0"}
	if !slices.Equal(got, want) {
		t.Errorf("Expected\n  %v\ngot\n  %v", want, got)
	}

	// Two versions, one tag lookup each — prod and dr share 1.0.0.
	if lookups := registry.lookups.Load(); lookups != 2 {
		t.Errorf("Expected each artifact's tag to be resolved once, the registry saw %d tag lookups", lookups)
	}
}

func TestOCIGeneratorDirectories(t *testing.T) {
	isolateOCI(t)
	mockFile := writeMockFile(t, `
- repoURL: oci://registry.example.com/apps
  revision: main
  files:
    apps/web/kustomization.yaml: "resources: []"
    apps/api/kustomization.yaml: "resources: []"
    apps/.hidden/kustomization.yaml: "resources: []"
`)

	parsed, err := parseApplicationSet([]byte(`
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: dirs
spec:
  goTemplate: true
  generators:
    - oci:
        repoURL: oci://registry.example.com/apps
        revision: main
        directories:
          - path: apps/*
  template:
    metadata:
      name: '{{ .path.basename }}'
    spec:
      project: default
      source: {repoURL: https://github.com/myorg/gitops, path: '{{ .path.path }}'}
      destination: {server: https://kubernetes.default.svc, namespace: default}
`))
	if err != nil {
		t.Fatalf("parseApplicationSet failed: %v", err)
	}

	apps, _, err := GenerateApplications(parsed, TemplateOptions{RepoRoot: ".", OCIArtifactsFile: mockFile})
	if err != nil {
		t.Fatalf("GenerateApplications failed: %v", err)
	}

	var names []string
	for _, app := range apps {
		names = append(names, app.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"api", "web"}) {
		t.Errorf("Expected one Application per directory in the artifact, got %v", names)
	}
}

// A mocked file can be written as a YAML object instead of as text.
func TestOCIArtifactsObjectFile(t *testing.T) {
	isolateOCI(t)
	artifacts, err := loadOCIArtifacts(writeMockFile(t, `
- repoURL: oci://registry.example.com/versions
  revision: develop
  files:
    versions.yaml:
      spec:
        images:
          backend: {tag: abc}
`))
	if err != nil {
		t.Fatalf("loadOCIArtifacts failed: %v", err)
	}

	artifact, err := artifacts[0].materialize()
	if err != nil {
		t.Fatalf("materialize failed: %v", err)
	}
	defer artifact.cleanup()

	repos := &localRepos{root: ".", oci: newOCICheckouts(&ociSources{mocks: artifacts})}
	files, err := repos.GetOciFiles(context.Background(), "oci://registry.example.com/versions", "develop", "", "versions.yaml", false)
	if err != nil {
		t.Fatalf("GetFiles failed: %v", err)
	}
	if got := string(files["versions.yaml"]); !strings.Contains(got, "backend:") || !strings.Contains(got, "tag: abc") {
		t.Errorf("Expected the object written out as YAML, got %q", got)
	}
}
