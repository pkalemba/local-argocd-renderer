package renderer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
)

// fakeRegistry is just enough of the OCI distribution API to serve artifacts
// to Argo CD's OCI client: tag and digest lookups, blobs and the tag list.
type fakeRegistry struct {
	repo      string
	manifests map[string][]byte // by digest
	tags      map[string]string // tag -> digest
	blobs     map[string][]byte
	pulls     atomic.Int32
	lookups   atomic.Int32
	server    *httptest.Server
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func newFakeRegistry(t *testing.T, repo string) *fakeRegistry {
	t.Helper()

	r := &fakeRegistry{repo: repo, manifests: map[string][]byte{}, tags: map[string]string{}, blobs: map[string][]byte{}}
	prefix := "/v2/" + repo + "/"

	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/v2/" || req.URL.Path == "/v2":
			w.WriteHeader(http.StatusOK)
		case req.URL.Path == prefix+"tags/list":
			tags := []string{}
			for tag := range r.tags {
				tags = append(tags, tag)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": tags})
		case strings.HasPrefix(req.URL.Path, prefix+"manifests/"):
			ref := strings.TrimPrefix(req.URL.Path, prefix+"manifests/")
			if !strings.HasPrefix(ref, "sha256:") {
				r.lookups.Add(1) // a tag being resolved
			}
			if digest, ok := r.tags[ref]; ok {
				ref = digest
			}
			manifest, ok := r.manifests[ref]
			if !ok {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", ref)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifest)))
			if req.Method != http.MethodHead {
				_, _ = w.Write(manifest)
			}
		case strings.HasPrefix(req.URL.Path, prefix+"blobs/"):
			digest := strings.TrimPrefix(req.URL.Path, prefix+"blobs/")
			blob, ok := r.blobs[digest]
			if !ok {
				http.NotFound(w, req)
				return
			}
			r.pulls.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Docker-Content-Digest", digest)
			w.Header().Set("Content-Length", fmt.Sprint(len(blob)))
			if req.Method != http.MethodHead {
				_, _ = w.Write(blob)
			}
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.server.Close)

	return r
}

// repoURL is the oci:// address the artifacts are served at.
func (r *fakeRegistry) repoURL() string {
	return "oci://" + strings.TrimPrefix(r.server.URL, "http://") + "/" + r.repo
}

// push publishes files as a single gzipped tar layer under tag.
func (r *fakeRegistry) push(t *testing.T, tag string, files map[string]string) {
	t.Helper()

	var layer bytes.Buffer
	gz := gzip.NewWriter(&layer)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	config := []byte("{}")
	layerBytes := layer.Bytes()
	r.blobs[sha(config)] = config
	r.blobs[sha(layerBytes)] = layerBytes

	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{
			"mediaType": "application/vnd.oci.empty.v1+json",
			"digest":    sha(config),
			"size":      len(config),
		},
		"layers": []map[string]any{{
			"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
			"digest":    sha(layerBytes),
			"size":      len(layerBytes),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	r.manifests[sha(manifest)] = manifest
	r.tags[tag] = sha(manifest)
}

func configMap(name, value string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: %s
data:
  value: %s
`, name, value)
}

// isolateOCI keeps a test away from the real cache and from any registry
// credentials on the machine running it.
func isolateOCI(t *testing.T) string {
	t.Helper()

	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("HELM_CONFIG_HOME", t.TempDir())
	t.Setenv("HELM_REGISTRY_CONFIG", "")

	return cache
}

func configMapValues(t *testing.T, result *TemplateResult) map[string]string {
	t.Helper()

	values := map[string]string{}
	for _, obj := range result.Objects {
		if obj.GetKind() != "ConfigMap" {
			continue
		}
		data, _, _ := unstructuredString(obj.Object, "data", "value")
		values[obj.GetName()] = data
	}
	return values
}

func unstructuredString(obj map[string]any, fields ...string) (string, bool, error) {
	var current any = obj
	for _, field := range fields {
		m, ok := current.(map[string]any)
		if !ok {
			return "", false, nil
		}
		current = m[field]
	}
	s, ok := current.(string)
	return s, ok, nil
}

func TestOCISourceApplication(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "manifests/app")
	registry.push(t, "1.0.0", map[string]string{
		"base/configmap.yaml": configMap("from-oci", "one"),
		"other/ignored.yaml":  configMap("ignored", "x"),
	})

	app := fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: oci-app
spec:
  project: default
  source:
    repoURL: %s
    targetRevision: 1.0.0
    path: base
  destination:
    server: https://kubernetes.default.svc
    namespace: oci
`, registry.repoURL())

	result, err := TemplateFromYAML(context.Background(), app, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}

	values := configMapValues(t, result)
	if len(values) != 1 || values["from-oci"] != "one" {
		t.Fatalf("Expected only the ConfigMap under base/, got %v", values)
	}

	obj := result.Objects[0]
	if obj.GetNamespace() != "oci" {
		t.Errorf("Expected the destination namespace to be applied, got %q", obj.GetNamespace())
	}
	if obj.GetLabels()[appLabelKey] != "oci-app" {
		t.Errorf("Expected the tracking label, got %v", obj.GetLabels())
	}
}

// The point of the OCI source in an ApplicationSet: one template, a different
// artifact version per generated Application.
func TestOCISourceApplicationSet(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "manifests/app")
	registry.push(t, "1.0.0", map[string]string{"configmap.yaml": configMap("app", "v1")})
	registry.push(t, "2.0.0", map[string]string{"configmap.yaml": configMap("app", "v2")})

	appSet := fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: oci-appset
spec:
  goTemplate: true
  generators:
    - list:
        elements:
          - env: staging
            version: 2.0.0
          - env: production
            version: 1.0.0
  template:
    metadata:
      name: app-{{ .env }}
    spec:
      project: default
      source:
        repoURL: %s
        targetRevision: '{{ .version }}'
        path: .
      destination:
        server: https://kubernetes.default.svc
        namespace: '{{ .env }}'
`, registry.repoURL())

	result, err := TemplateFromYAML(context.Background(), appSet, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}

	if result.ApplicationsProcessed != 2 {
		t.Fatalf("Expected 2 applications, got %d", result.ApplicationsProcessed)
	}

	got := map[string]string{}
	for _, app := range result.Applications {
		if len(app.Objects) != 1 {
			t.Fatalf("Expected one object for %s, got %d", app.Name, len(app.Objects))
		}
		value, _, _ := unstructuredString(app.Objects[0].Object, "data", "value")
		got[app.Name] = app.Namespace + "=" + value
	}

	want := map[string]string{"app-production": "production=v1", "app-staging": "staging=v2"}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s: expected %q, got %q", name, value, got[name])
		}
	}
}

func TestOCISourceSemverConstraint(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "manifests/app")
	registry.push(t, "1.2.0", map[string]string{"configmap.yaml": configMap("app", "old")})
	registry.push(t, "1.3.1", map[string]string{"configmap.yaml": configMap("app", "new")})
	registry.push(t, "2.0.0", map[string]string{"configmap.yaml": configMap("app", "next-major")})

	app := &v1alpha1.Application{}
	app.Name = "semver"
	app.Spec.Source = &v1alpha1.ApplicationSource{RepoURL: registry.repoURL(), TargetRevision: "~1.2", Path: "."}

	result, err := renderApplication(context.Background(), app, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	// ~1.2 allows patch releases of 1.2 only.
	if got := configMapValues(t, result)["app"]; got != "old" {
		t.Errorf("Expected ~1.2 to resolve to 1.2.0, got the artifact holding %q", got)
	}

	app.Spec.Source.TargetRevision = "^1.0"
	result, err = renderApplication(context.Background(), app, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if got := configMapValues(t, result)["app"]; got != "new" {
		t.Errorf("Expected ^1.0 to resolve to 1.3.1, got the artifact holding %q", got)
	}
}

// The artifact is kept by digest, so a second render does not download it again,
// and nothing unpacked is left behind.
func TestOCISourceCache(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "manifests/app")
	registry.push(t, "1.0.0", map[string]string{"configmap.yaml": configMap("app", "v1")})

	app := &v1alpha1.Application{}
	app.Name = "cached"
	app.Spec.Source = &v1alpha1.ApplicationSource{RepoURL: registry.repoURL(), TargetRevision: "1.0.0", Path: "."}
	opts := TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true}

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	if _, err := renderApplication(context.Background(), app, opts); err != nil {
		t.Fatalf("First render failed: %v", err)
	}
	pulls := registry.pulls.Load()

	if _, err := renderApplication(context.Background(), app, opts); err != nil {
		t.Fatalf("Second render failed: %v", err)
	}
	if again := registry.pulls.Load(); again != pulls {
		t.Errorf("Expected the cached artifact to be reused, blobs were fetched %d more times", again-pulls)
	}

	leftovers, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("Expected the unpacked artifact to be removed, found %v", leftovers)
	}
}

func TestOCISourceErrors(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "manifests/app")
	registry.push(t, "1.0.0", map[string]string{"configmap.yaml": configMap("app", "v1")})

	for _, tc := range []struct {
		name     string
		revision string
		path     string
		expected string
	}{
		{name: "missing revision", revision: "", path: ".", expected: "targetRevision is required"},
		{name: "unknown tag", revision: "9.9.9", path: ".", expected: "9.9.9"},
		{name: "path escaping the artifact", revision: "1.0.0", path: "../..", expected: "outside"},
		{name: "missing path", revision: "1.0.0", path: "nope", expected: "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &v1alpha1.Application{}
			app.Name = "broken"
			app.Spec.Source = &v1alpha1.ApplicationSource{RepoURL: registry.repoURL(), TargetRevision: tc.revision, Path: tc.path}

			_, err := renderApplication(context.Background(), app, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true})
			if err == nil || !strings.Contains(err.Error(), tc.expected) {
				t.Fatalf("Expected an error mentioning %q, got %v", tc.expected, err)
			}
		})
	}
}

// docker login, oras login and helm registry login all write the same format.
func TestOCICredentials(t *testing.T) {
	isolateOCI(t)
	dockerConfig := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dockerConfig)

	config := `{"auths":{"registry.example.com":{"auth":"` + base64.StdEncoding.EncodeToString([]byte("user:secret")) + `"}}}`
	if err := os.WriteFile(filepath.Join(dockerConfig, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	creds, err := ociCredentials(context.Background(), "oci://registry.example.com/team/app")
	if err != nil {
		t.Fatalf("ociCredentials failed: %v", err)
	}
	if creds.Username != "user" || creds.Password != "secret" {
		t.Errorf("Expected the docker login credentials, got %q/%q", creds.Username, creds.Password)
	}

	creds, err = ociCredentials(context.Background(), "oci://other.example.com/app")
	if err != nil {
		t.Fatalf("ociCredentials failed: %v", err)
	}
	if creds.Username != "" || creds.Password != "" {
		t.Errorf("Expected anonymous access to a registry with no login, got %q", creds.Username)
	}
}

func TestOCIRefSourceIsRejected(t *testing.T) {
	app := &v1alpha1.Application{}
	app.Name = "oci-ref"
	app.Spec.Sources = v1alpha1.ApplicationSources{
		{RepoURL: "oci://registry.example.com/values", TargetRevision: "1.0.0", Ref: "values"},
		{
			RepoURL: "https://github.com/myorg/myrepo",
			Path:    "examples/multi-source-ref/input/chart",
			Helm:    &v1alpha1.ApplicationSourceHelm{ValueFiles: []string{"$values/production.yaml"}},
		},
	}

	_, err := renderApplication(context.Background(), app, TemplateOptions{RepoRoot: "."})
	if err == nil || !strings.Contains(err.Error(), "'ref' sources must be Git repositories") {
		t.Fatalf("Expected a $ref into an OCI artifact to be refused, got %v", err)
	}
}

func writeMockFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "oci-artifacts.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOCIArtifactsFileErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		content  string
		expected string
	}{
		{
			name:     "not an oci repoURL",
			content:  "- repoURL: https://example.com/app\n  files: {a.yaml: x}\n",
			expected: "must start with oci://",
		},
		{
			name:     "neither path nor files",
			content:  "- repoURL: oci://example.com/app\n  revision: 1.0.0\n",
			expected: "needs either path or files",
		},
		{
			name:     "both path and files",
			content:  "- repoURL: oci://example.com/app\n  path: dir\n  files: {a.yaml: x}\n",
			expected: "sets both path and files",
		},
		{
			name:     "file escaping the artifact",
			content:  "- repoURL: oci://example.com/app\n  files: {../a.yaml: x}\n",
			expected: "relative path inside the artifact",
		},
		{
			name:     "misspelt field",
			content:  "- repoURL: oci://example.com/app\n  revison: 1.0.0\n  files: {a.yaml: x}\n",
			expected: "revison",
		},
		{
			name:     "duplicate",
			content:  "- repoURL: oci://example.com/app\n  revision: 1.0.0\n  files: {a.yaml: x}\n- repoURL: oci://example.com/app/\n  revision: 1.0.0\n  files: {a.yaml: y}\n",
			expected: "more than once",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadOCIArtifacts(writeMockFile(t, tc.content))
			if err == nil || !strings.Contains(err.Error(), tc.expected) {
				t.Fatalf("Expected an error mentioning %q, got %v", tc.expected, err)
			}
		})
	}
}

func TestFindOCIArtifact(t *testing.T) {
	artifacts := []mockOCIArtifact{
		{RepoURL: "oci://example.com/app", Revision: "1.0.0"},
		{RepoURL: "oci://example.com/app", Revision: "1.1.0"},
		{RepoURL: "oci://example.com/app", Revision: "latest"},
		{RepoURL: "oci://example.com/any"},
		{RepoURL: "oci://example.com/any", Revision: "2.0.0"},
	}

	for _, tc := range []struct {
		name, repoURL, revision string
		want                    string // revision of the entry found; "*" for the wildcard
		found                   bool
		err                     string
	}{
		{name: "exact tag", repoURL: "oci://example.com/app", revision: "1.0.0", want: "1.0.0", found: true},
		{name: "non-semver tag", repoURL: "oci://example.com/app", revision: "latest", want: "latest", found: true},
		{name: "trailing slash", repoURL: "oci://example.com/app/", revision: "1.0.0", want: "1.0.0", found: true},
		{name: "constraint", repoURL: "oci://example.com/app", revision: "^1.0", want: "1.1.0", found: true},
		{name: "exact beats wildcard", repoURL: "oci://example.com/any", revision: "2.0.0", want: "2.0.0", found: true},
		{name: "wildcard", repoURL: "oci://example.com/any", revision: "9.9.9", want: "*", found: true},
		{name: "unmocked revision", repoURL: "oci://example.com/app", revision: "3.0.0", found: true, err: "mocked: 1.0.0, 1.1.0, latest"},
		{name: "unmocked repository", repoURL: "oci://example.com/other", revision: "1.0.0", found: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact, found, err := findOCIArtifact(artifacts, tc.repoURL, tc.revision)
			if found != tc.found {
				t.Fatalf("Expected found=%v, got %v", tc.found, found)
			}
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("Expected an error mentioning %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			if !found {
				return
			}
			got := artifact.Revision
			if got == "" {
				got = "*"
			}
			if got != tc.want {
				t.Errorf("Expected the %q entry, got %q", tc.want, got)
			}
		})
	}
}

// Mocked repositories never reach the network; the others still do, so a mock
// file can cover just the artifacts that are not published yet.
func TestOCIArtifactsMockAndRegistry(t *testing.T) {
	isolateOCI(t)
	registry := newFakeRegistry(t, "manifests/real")
	registry.push(t, "1.0.0", map[string]string{"configmap.yaml": configMap("real", "from-registry")})

	mockFile := writeMockFile(t, `
- repoURL: oci://registry.invalid/manifests/mocked
  revision: 2.0.0
  files:
    deep/dir/configmap.yaml: |
      apiVersion: v1
      kind: ConfigMap
      metadata:
        name: mocked
      data:
        value: from-yaml
`)

	app := fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: mixed
spec:
  project: default
  sources:
    - repoURL: oci://registry.invalid/manifests/mocked
      targetRevision: 2.0.0
      path: deep/dir
    - repoURL: %s
      targetRevision: 1.0.0
      path: .
  destination:
    server: https://kubernetes.default.svc
    namespace: mixed
`, registry.repoURL())

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	result, err := TemplateFromYAML(context.Background(), app, TemplateOptions{RepoRoot: ".", OCIPlainHTTP: true, OCIArtifactsFile: mockFile})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}

	values := configMapValues(t, result)
	if values["mocked"] != "from-yaml" || values["real"] != "from-registry" {
		t.Errorf("Expected one ConfigMap from the mock and one from the registry, got %v", values)
	}

	leftovers, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("Expected the mocked artifact's directory to be removed, found %v", leftovers)
	}
}
