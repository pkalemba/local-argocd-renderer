package renderer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/argoproj/argo-cd/v3/applicationset/services"
	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/argoproj/argo-cd/v3/util/git"
)

// localRepos serves the ApplicationSet Git generator from a local checkout instead
// of from a repo-server. Just like the Application renderer, every repoURL and
// revision resolves to RepoRoot; nothing is fetched.
//
// It mirrors what reposerver's Service.GetGitFiles and Service.GetGitDirectories do
// once a revision has been checked out.
type localRepos struct {
	root string
	// oci serves the artifacts the oci generator reads. Nil when there is none.
	oci *ociCheckouts
}

var _ services.Repos = (*localRepos)(nil)

func newLocalRepos(repoRoot string) services.Repos {
	return &localRepos{root: repoRoot}
}

// GetFiles returns the contents of the files matching pattern, keyed by their path
// relative to the repository root.
func (r *localRepos) GetFiles(ctx context.Context, repoURL, _, _, pattern string, _ bool, _ *v1alpha1.SourceIntegrity) (map[string][]byte, error) {
	root, err := r.checkout()
	if err != nil {
		return nil, err
	}

	// The git client globs the working tree when the new file globbing is enabled,
	// which also works on a checkout that is not a git repository.
	gitClient, err := git.NewClientExt(repoURL, root, git.NopCreds{}, false, false, "", "")
	if err != nil {
		return nil, fmt.Errorf("error creating git client for %q: %w", repoURL, err)
	}

	paths, err := gitClient.LsFiles(ctx, pattern, true)
	if err != nil {
		return nil, fmt.Errorf("error listing files matching %q: %w", pattern, err)
	}

	files := make(map[string][]byte, len(paths))
	for _, path := range paths {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			return nil, fmt.Errorf("error reading %q: %w", path, err)
		}
		if info.IsDir() { // Skip directories: files only
			continue
		}

		contents, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return nil, fmt.Errorf("error reading %q: %w", path, err)
		}
		files[path] = contents
	}

	return files, nil
}

// GetDirectories returns every directory below the repository root, as paths
// relative to that root. Hidden directories are skipped, matching the repo-server
// default.
func (r *localRepos) GetDirectories(_ context.Context, _, _, _ string, _ bool, _ *v1alpha1.SourceIntegrity) ([]string, error) {
	root, err := r.checkout()
	if err != nil {
		return nil, err
	}

	return directoriesBelow(root)
}

// GetOciFiles serves the oci generator's files out of the artifact, mirroring
// reposerver's Service.GetOciFiles once the artifact is extracted: the pattern
// is a doublestar glob over the artifact, "." meaning every file in it, and a
// path that does not resolve inside the artifact is skipped.
func (r *localRepos) GetOciFiles(ctx context.Context, repoURL, revision, _, pattern string, _ bool) (map[string][]byte, error) {
	extracted, err := r.artifact(ctx, repoURL, revision)
	if err != nil {
		return nil, err
	}

	if pattern == "" || pattern == "." {
		pattern = "**"
	}

	root, err := os.OpenRoot(extracted)
	if err != nil {
		return nil, fmt.Errorf("error opening OCI artifact %s: %w", repoURL, err)
	}
	defer root.Close()

	matches, err := doublestar.Glob(root.FS(), pattern)
	if err != nil {
		return nil, fmt.Errorf("error matching %q in OCI artifact %s: %w", pattern, repoURL, err)
	}

	files := make(map[string][]byte, len(matches))
	for _, path := range matches {
		info, err := root.Stat(path)
		if err != nil {
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				continue // a symlink out of the artifact
			}
			return nil, fmt.Errorf("error reading %q in OCI artifact %s: %w", path, repoURL, err)
		}
		if info.IsDir() {
			continue
		}

		contents, err := root.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("error reading %q in OCI artifact %s: %w", path, repoURL, err)
		}
		files[path] = contents
	}

	return files, nil
}

// GetOciDirectories serves the oci generator's directories out of the artifact,
// walked the same way as a checkout.
func (r *localRepos) GetOciDirectories(ctx context.Context, repoURL, revision, _ string, _ bool) ([]string, error) {
	extracted, err := r.artifact(ctx, repoURL, revision)
	if err != nil {
		return nil, err
	}

	return directoriesBelow(extracted)
}

func (r *localRepos) checkout() (string, error) {
	root, err := filepath.Abs(r.root)
	if err != nil {
		return "", fmt.Errorf("error resolving repo root %q: %w", r.root, err)
	}
	return root, nil
}

func (r *localRepos) artifact(ctx context.Context, repoURL, revision string) (string, error) {
	if r.oci == nil {
		return "", fmt.Errorf("cannot read OCI artifact %s: OCI repositories are not available here", repoURL)
	}
	return r.oci.root(ctx, repoURL, revision)
}

// directoriesBelow returns every directory below root, as paths relative to it.
// Hidden directories are skipped, matching the repo-server default.
func directoriesBelow(root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, fnErr error) error {
		if fnErr != nil {
			return fmt.Errorf("error walking the file tree: %w", fnErr)
		}
		if !entry.IsDir() { // Skip files: directories only
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			return filepath.SkipDir // Skip hidden directory
		}

		relativePath, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("error constructing relative repo path: %w", err)
		}
		if relativePath == "." { // Exclude '.' from results
			return nil
		}

		paths = append(paths, relativePath)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("error walking %q: %w", root, err)
	}

	return paths, nil
}
