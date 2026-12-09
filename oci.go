package renderer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"oras.land/oras-go/v2/registry/remote/credentials"

	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	argopath "github.com/argoproj/argo-cd/v3/util/app/path"
	"github.com/argoproj/argo-cd/v3/util/oci"
)

// ociLayerMediaTypes are the layer media types the repo-server accepts by default
// (argocd-repo-server --oci-layer-media-types).
var ociLayerMediaTypes = []string{
	"application/vnd.oci.image.layer.v1.tar",
	"application/vnd.oci.image.layer.v1.tar+gzip",
	"application/vnd.cncf.helm.chart.content.v1.tar+gzip",
}

// ociManifestMaxExtractedSize is the repo-server's default cap on the size of an
// artifact once unpacked (--oci-manifest-max-extracted-size, 1G).
const ociManifestMaxExtractedSize = 1 << 30

// isOCISource reports whether a source is an OCI artifact in the sense Argo CD
// 3.1 introduced: an `oci://` repoURL with a path inside the artifact, and no
// chart. A source naming a chart keeps going through `helm pull`, which already
// handles `oci://` registries.
func isOCISource(source *v1alpha1.ApplicationSource) bool {
	return source.IsOCI() && !source.IsHelm()
}

// ociArtifact is an OCI artifact pulled and unpacked for one render.
type ociArtifact struct {
	// root is the directory the artifact was unpacked into; the source's path is
	// resolved against it the way a Git source's is against the checkout.
	root string
	// digest is what targetRevision resolved to.
	digest  string
	cleanup func()
}

// pullOCIArtifact resolves revision (a tag, a digest, or a semver constraint over
// the repository's tags) and unpacks the artifact, the same way the repo-server
// does for an OCI source: through Argo CD's own OCI client, with the same media
// type allowlist, size cap and refusal of out-of-bounds symlinks.
//
// The downloaded artifact is cached under the XDG cache directory keyed by its
// digest, so only the tag lookup goes to the registry a second time. Tags move,
// so that lookup is not cached — the repo-server does not cache it for long
// either.
func pullOCIArtifact(ctx context.Context, repoURL, revision string, plainHTTP bool) (*ociArtifact, error) {
	if revision == "" {
		return nil, fmt.Errorf("targetRevision is required for an OCI source: it names the tag or digest to pull")
	}

	cacheDir, err := getCacheDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get cache directory: %w", err)
	}
	ociCacheDir := filepath.Join(cacheDir, "local-argocd-renderer")
	if err := os.MkdirAll(ociCacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create OCI cache directory: %w", err)
	}

	creds, err := ociCredentials(ctx, repoURL)
	if err != nil {
		return nil, err
	}
	creds.InsecureHTTPOnly = plainHTTP

	client, err := oci.NewClient(repoURL, creds, "", "", ociLayerMediaTypes,
		oci.WithImagePaths(&digestPaths{root: ociCacheDir}),
		oci.WithManifestMaxExtractedSize(ociManifestMaxExtractedSize),
		oci.WithEventHandlers(noopOCIEventHandlers()),
	)
	if err != nil {
		return nil, fmt.Errorf("error creating OCI client for %q: %w", repoURL, err)
	}

	digest, err := client.ResolveRevision(ctx, revision, true)
	if err != nil {
		return nil, fmt.Errorf("error resolving %q in %q: %w", revision, repoURL, err)
	}

	root, closer, err := client.Extract(ctx, digest)
	if err != nil {
		if root != "" {
			os.RemoveAll(root)
		}
		// A half-written cache entry would otherwise fail every later render.
		_ = client.CleanCache(digest)
		return nil, fmt.Errorf("error pulling %s@%s: %w", repoURL, digest, err)
	}
	cleanup := func() { _ = closer.Close() }

	if err := argopath.CheckOutOfBoundsSymlinks(root); err != nil {
		cleanup()
		var oob *argopath.OutOfBoundsSymlinkError
		if errors.As(err, &oob) {
			return nil, fmt.Errorf("oci image contains out-of-bounds symlinks. file: %s", oob.File)
		}
		return nil, err
	}

	return &ociArtifact{root: root, digest: digest, cleanup: cleanup}, nil
}

// ociCredentials looks the registry up in the credentials `docker login`,
// `oras login` and `helm registry login` leave behind, in that order. Anonymous
// access is what is left when none of them has an entry.
//
// Argo CD takes them from a repository secret instead; there is no API server to
// keep those here, and a developer pulling an artifact by hand has already logged
// in with one of these tools.
func ociCredentials(ctx context.Context, repoURL string) (oci.Creds, error) {
	parsed, err := url.Parse(repoURL)
	if err != nil {
		return oci.Creds{}, fmt.Errorf("invalid OCI repoURL %q: %w", repoURL, err)
	}
	host := parsed.Host

	var stores []credentials.Store
	if docker, err := credentials.NewStoreFromDocker(credentials.StoreOptions{}); err == nil {
		stores = append(stores, docker)
	}
	if helmConfig := helmRegistryConfig(); helmConfig != "" {
		if helm, err := credentials.NewStore(helmConfig, credentials.StoreOptions{}); err == nil {
			stores = append(stores, helm)
		}
	}
	if len(stores) == 0 {
		return oci.Creds{}, nil
	}

	cred, err := credentials.NewStoreWithFallbacks(stores[0], stores[1:]...).Get(ctx, host)
	if err != nil {
		return oci.Creds{}, fmt.Errorf("error reading credentials for %q: %w", host, err)
	}

	username, password := cred.Username, cred.Password
	// An identity token is sent as the password of the reserved user
	// "<token>", which is how the Docker CLI stores one.
	if password == "" && cred.RefreshToken != "" {
		username, password = "<token>", cred.RefreshToken
	}

	return oci.Creds{Username: username, Password: password}, nil
}

// helmRegistryConfig returns where `helm registry login` stores its credentials,
// following helm's own lookup: HELM_REGISTRY_CONFIG, then the helm config
// directory.
func helmRegistryConfig() string {
	if config := os.Getenv("HELM_REGISTRY_CONFIG"); config != "" {
		return config
	}

	configHome := os.Getenv("HELM_CONFIG_HOME")
	if configHome == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		configHome = filepath.Join(base, "helm")
	}

	config := filepath.Join(configHome, "registry", "config.json")
	if _, err := os.Stat(config); err != nil {
		return ""
	}
	return config
}

// digestPaths names the file each downloaded artifact is kept in after the key
// the OCI client gives it — the repository and the digest — rather than at
// random, as the repo-server's in-process cache does, so that the cache survives
// from one run to the next.
type digestPaths struct {
	root string
}

func (p *digestPaths) path(key string) string {
	hash := sha256.Sum256([]byte(key))
	return filepath.Join(p.root, "oci-"+hex.EncodeToString(hash[:])+".tar")
}

func (p *digestPaths) Add(string, string) {}

func (p *digestPaths) GetPath(key string) (string, error) { return p.path(key), nil }

func (p *digestPaths) GetPathIfExists(key string) string {
	path := p.path(key)
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

func (p *digestPaths) GetPaths() map[string]string { return map[string]string{} }

// noopOCIEventHandlers fills in the metric hooks the client calls unconditionally.
func noopOCIEventHandlers() oci.EventHandlers {
	done := func(string) func() { return func() {} }
	failed := func(string) func(string) { return func(string) {} }
	return oci.EventHandlers{
		OnExtract:             done,
		OnResolveRevision:     done,
		OnDigestMetadata:      done,
		OnTestRepo:            done,
		OnGetTags:             done,
		OnExtractFail:         failed,
		OnResolveRevisionFail: failed,
		OnDigestMetadataFail:  failed,
		OnTestRepoFail:        done,
		OnGetTagsFail:         done,
	}
}
