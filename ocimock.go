package renderer

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/argoproj/argo-cd/v3/util/versions"
)

// mockOCIArtifact is one OCI artifact as written in an --oci-artifacts file: the
// repository and tag an OCI source names, and what the artifact holds — either
// written out inline under files, or as a directory on disk.
type mockOCIArtifact struct {
	RepoURL string `json:"repoURL"`
	// Revision is the tag the artifact is published under. Left empty, the entry
	// stands for every revision of RepoURL that no other entry names.
	Revision string `json:"revision,omitempty"`
	// Path is a directory holding the artifact's contents, relative to the file
	// the entry is written in.
	Path string `json:"path,omitempty"`
	// Files holds the artifact's contents inline, keyed by their path inside it.
	// A value is either the file's text, or — handier for the YAML files an oci
	// generator reads — a YAML object, which is written out as YAML.
	Files map[string]any `json:"files,omitempty"`

	// dir is Path resolved against the file the entry came from.
	dir string
}

// loadOCIArtifacts reads the mocked artifacts from a file or from every
// *.yaml/*.yml file in a directory. Each document is a list of artifacts.
func loadOCIArtifacts(path string) ([]mockOCIArtifact, error) {
	files, err := yamlFiles(path, "OCI artifacts")
	if err != nil {
		return nil, err
	}

	var artifacts []mockOCIArtifact
	seen := map[string]bool{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("failed to read OCI artifacts from %q: %w", file, err)
		}

		fileArtifacts, err := parseOCIArtifacts(data, filepath.Dir(file))
		if err != nil {
			return nil, fmt.Errorf("failed to parse OCI artifacts from %q: %w", file, err)
		}

		for _, artifact := range fileArtifacts {
			key := artifact.RepoURL + "@" + artifact.Revision
			if seen[key] {
				return nil, fmt.Errorf("OCI artifact %s is defined more than once", describeMock(artifact))
			}
			seen[key] = true
		}

		artifacts = append(artifacts, fileArtifacts...)
	}

	return artifacts, nil
}

func parseOCIArtifacts(data []byte, baseDir string) ([]mockOCIArtifact, error) {
	var artifacts []mockOCIArtifact

	reader := k8syaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for {
		doc, err := reader.Read()
		if err == io.EOF {
			return artifacts, nil
		}
		if err != nil {
			return nil, err
		}

		// Strict, so that a misspelt field is reported instead of leaving an
		// artifact that quietly holds nothing.
		var docArtifacts []mockOCIArtifact
		if err := yaml.UnmarshalStrict(doc, &docArtifacts); err != nil {
			return nil, err
		}

		for i := range docArtifacts {
			artifact := &docArtifacts[i]
			if !strings.HasPrefix(artifact.RepoURL, "oci://") {
				return nil, fmt.Errorf("OCI artifact repoURL %q must start with oci://", artifact.RepoURL)
			}
			artifact.RepoURL = normalizeOCIRepoURL(artifact.RepoURL)

			switch {
			case artifact.Path != "" && artifact.Files != nil:
				return nil, fmt.Errorf("OCI artifact %s sets both path and files; use one", describeMock(*artifact))
			case artifact.Path == "" && artifact.Files == nil:
				return nil, fmt.Errorf("OCI artifact %s needs either path or files", describeMock(*artifact))
			case artifact.Path != "":
				artifact.dir = artifact.Path
				if !filepath.IsAbs(artifact.dir) {
					artifact.dir = filepath.Join(baseDir, artifact.dir)
				}
			}

			for name := range artifact.Files {
				if !filepath.IsLocal(filepath.FromSlash(name)) {
					return nil, fmt.Errorf("OCI artifact %s: file %q must be a relative path inside the artifact", describeMock(*artifact), name)
				}
			}
		}

		artifacts = append(artifacts, docArtifacts...)
	}
}

func normalizeOCIRepoURL(repoURL string) string {
	return strings.TrimSuffix(repoURL, "/")
}

func describeMock(artifact mockOCIArtifact) string {
	if artifact.Revision == "" {
		return artifact.RepoURL + " (any revision)"
	}
	return artifact.RepoURL + "@" + artifact.Revision
}

// findOCIArtifact picks the mocked artifact a source resolves to, the way the
// registry would: an exact tag first, then — for a semver constraint — the
// highest mocked tag satisfying it, and last an entry without a revision.
//
// A repository with no entry at all is not mocked, and found is false: it is
// pulled from its registry. One that has entries but none for this revision is
// an error rather than a pull, since a half-mocked repository is a mistake far
// more often than it is intended.
func findOCIArtifact(artifacts []mockOCIArtifact, repoURL, revision string) (artifact *mockOCIArtifact, found bool, err error) {
	repoURL = normalizeOCIRepoURL(repoURL)

	var candidates []*mockOCIArtifact
	var wildcard *mockOCIArtifact
	for i := range artifacts {
		if artifacts[i].RepoURL != repoURL {
			continue
		}
		if artifacts[i].Revision == "" {
			wildcard = &artifacts[i]
			continue
		}
		candidates = append(candidates, &artifacts[i])
	}
	if len(candidates) == 0 && wildcard == nil {
		return nil, false, nil
	}

	for _, candidate := range candidates {
		if candidate.Revision == revision {
			return candidate, true, nil
		}
	}

	if versions.IsConstraint(revision) && len(candidates) > 0 {
		tags := make([]string, len(candidates))
		for i, candidate := range candidates {
			tags[i] = candidate.Revision
		}
		if version, err := versions.MaxVersion(revision, tags, ""); err == nil {
			for _, candidate := range candidates {
				if candidate.Revision == version {
					return candidate, true, nil
				}
			}
		}
	}

	if wildcard != nil {
		return wildcard, true, nil
	}

	revisions := make([]string, len(candidates))
	for i, candidate := range candidates {
		revisions[i] = candidate.Revision
	}
	slices.Sort(revisions)
	return nil, true, fmt.Errorf("no mocked OCI artifact for %s matches revision %q (mocked: %s)", repoURL, revision, strings.Join(revisions, ", "))
}

// materialize lays the artifact out on disk the way an unpacked one would be.
// Inline files are written to a temporary directory the cleanup removes; a
// directory is used where it is.
func (m *mockOCIArtifact) materialize() (*ociArtifact, error) {
	if m.Files == nil {
		root, err := filepath.Abs(m.dir)
		if err != nil {
			return nil, fmt.Errorf("error resolving OCI artifact directory %q: %w", m.Path, err)
		}
		info, err := os.Stat(root)
		if err != nil {
			return nil, fmt.Errorf("OCI artifact %s: %w", describeMock(*m), err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("OCI artifact %s: path %q is not a directory", describeMock(*m), m.Path)
		}
		return &ociArtifact{root: root, cleanup: func() {}}, nil
	}

	root, err := os.MkdirTemp("", "oci-artifact-*")
	if err != nil {
		return nil, fmt.Errorf("error creating a directory for OCI artifact %s: %w", describeMock(*m), err)
	}
	cleanup := func() { os.RemoveAll(root) }

	for name, value := range m.Files {
		content, err := mockFileContent(value)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("OCI artifact %s: file %q: %w", describeMock(*m), name, err)
		}

		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			cleanup()
			return nil, fmt.Errorf("error writing OCI artifact %s: %w", describeMock(*m), err)
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			cleanup()
			return nil, fmt.Errorf("error writing OCI artifact %s: %w", describeMock(*m), err)
		}
	}

	return &ociArtifact{root: root, cleanup: cleanup}, nil
}

// ociSources resolves OCI sources to an artifact on disk: a mocked one when the
// repository is listed in --oci-artifacts, one pulled from the registry
// otherwise.
type ociSources struct {
	mocks     []mockOCIArtifact
	plainHTTP bool
}

func newOCISources(opts TemplateOptions) (*ociSources, error) {
	sources := &ociSources{plainHTTP: opts.OCIPlainHTTP}
	if opts.OCIArtifactsFile == "" {
		return sources, nil
	}

	mocks, err := loadOCIArtifacts(opts.OCIArtifactsFile)
	if err != nil {
		return nil, err
	}
	sources.mocks = mocks

	return sources, nil
}

func (s *ociSources) resolve(ctx context.Context, repoURL, revision string) (*ociArtifact, error) {
	mock, found, err := findOCIArtifact(s.mocks, repoURL, revision)
	if err != nil {
		return nil, err
	}
	if found {
		return mock.materialize()
	}

	return pullOCIArtifact(ctx, repoURL, revision, s.plainHTTP)
}

// mockFileContent is what an inline file of a mocked artifact holds: a string
// as it is, anything else serialized as YAML.
func mockFileContent(value any) ([]byte, error) {
	if text, ok := value.(string); ok {
		return []byte(text), nil
	}
	return yaml.Marshal(value)
}
