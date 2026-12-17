package renderer

import (
	"context"
	"fmt"
	"sync"
)

// ociCheckouts resolves each OCI artifact the generators read once per
// ApplicationSet, and removes what was unpacked when the expansion is done. A
// matrix asks for the second generator's files once per parameter set of the
// first, which would otherwise mean a tag lookup per cluster.
type ociCheckouts struct {
	sources *ociSources

	mu        sync.Mutex
	artifacts map[string]*ociArtifact
}

func newOCICheckouts(sources *ociSources) *ociCheckouts {
	return &ociCheckouts{sources: sources, artifacts: map[string]*ociArtifact{}}
}

func (c *ociCheckouts) root(ctx context.Context, repoURL, revision string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalizeOCIRepoURL(repoURL) + "@" + revision
	if artifact, ok := c.artifacts[key]; ok {
		return artifact.root, nil
	}

	artifact, err := c.sources.resolve(ctx, repoURL, revision)
	if err != nil {
		return "", fmt.Errorf("error reading OCI artifact %s for the oci generator: %w", key, err)
	}
	c.artifacts[key] = artifact

	return artifact.root, nil
}

func (c *ociCheckouts) close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for key, artifact := range c.artifacts {
		artifact.cleanup()
		delete(c.artifacts, key)
	}
}
