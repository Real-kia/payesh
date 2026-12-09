package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Real-kia/payesh/internal/release"
)

// nodeCoreArtifacts are the files the hub keeps per architecture for new
// nodes; the same set install.sh writes to the architecture matrix.
var nodeCoreArtifacts = []string{"payesh-install", "payesh-agent", "payesh-privd", "payesh"}

var plainRelease = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

const (
	maxNodeArchiveBytes = 256 << 20
	cacheDigestsFile    = "digests.json"
)

// ErrNodeArtifactsStale reports that the hub cannot hand out the core release
// it is meant to install on new nodes.
var ErrNodeArtifactsStale = errors.New("hub installation files do not match the release to install")

// NodeArtifactResolver decides which core release a new node gets and finds
// that release's files. By default the release is the hub's own version. The
// root-installed architecture matrix is used only while its VERSION stamp
// matches; otherwise the release's signed archives are fetched and verified
// into CacheDir, so a hub never hands out files older than itself.
type NodeArtifactResolver struct {
	// Release is the core release new nodes get, normally the hub's version.
	Release   string
	MatrixDir string
	// CacheDir is writable by the hub process.
	CacheDir   string
	Repository string
	KeyID      string
	PublicKey  ed25519.PublicKey
	Client     *http.Client
	Token      string
	// DownloadBase overrides https://github.com/<repo>/releases/download in tests.
	DownloadBase string

	mu sync.Mutex
}

// Resolved is the set of files for one installation and the release they are.
type Resolved struct {
	Paths   map[string]string
	Version string
}

// Select returns the installation files for arch and role.
func (r *NodeArtifactResolver) Select(ctx context.Context, installer string, hubPaths map[string]string, arch, role string, verify func(string, string) error) (Resolved, error) {
	stamp := r.matrixStamp()
	if !plainRelease.MatchString(r.Release) {
		// A development hub has no published release to compare with; keep
		// the files installed with it and report what they are, if known.
		paths, err := SelectLinuxArtifacts(installer, hubPaths, r.MatrixDir, arch, role, verify)
		return Resolved{Paths: paths, Version: stamp}, err
	}
	if stamp == r.Release {
		paths, err := SelectLinuxArtifacts(installer, hubPaths, r.MatrixDir, arch, role, verify)
		if err == nil {
			err = requireFrom(paths, r.MatrixDir, arch)
		}
		if err == nil {
			return Resolved{Paths: paths, Version: r.Release}, nil
		}
	}
	dir, err := r.ensureCached(ctx, arch)
	if err != nil {
		have := stamp
		if have == "" {
			have = "unversioned"
		}
		return Resolved{}, fmt.Errorf("%w: the hub runs %s but its linux/%s node files are %s, and release v%s could not be fetched: %v", ErrNodeArtifactsStale, r.Release, arch, have, r.Release, err)
	}
	paths, err := SelectLinuxArtifacts(installer, hubPaths, dir, arch, role, verify)
	if err == nil {
		err = requireFrom(paths, dir, arch)
	}
	if err != nil {
		return Resolved{}, err
	}
	return Resolved{Paths: paths, Version: r.Release}, nil
}

// requireFrom makes sure every node core file came from dir, never from a
// fallback that may be another version.
func requireFrom(paths map[string]string, dir, arch string) error {
	for _, name := range nodeCoreArtifacts {
		if path, ok := paths[name]; ok && path != filepath.Join(dir, name+"-linux-"+arch) {
			return fmt.Errorf("%w: %s for linux/%s is missing", ErrNodeArtifactsStale, name, arch)
		}
	}
	return nil
}

func (r *NodeArtifactResolver) matrixStamp() string {
	if r.MatrixDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(r.MatrixDir, "VERSION"))
	if err != nil || len(raw) > 64 {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// ensureCached returns a directory holding verified node core files of
// r.Release for arch, downloading and verifying them when absent.
func (r *NodeArtifactResolver) ensureCached(ctx context.Context, arch string) (string, error) {
	if r.CacheDir == "" {
		return "", errors.New("no release cache is configured")
	}
	if arch != "amd64" && arch != "arm64" {
		return "", errors.New("node architecture is not supported")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	dir := filepath.Join(r.CacheDir, r.Release, "linux-"+arch)
	if cachedComplete(dir, arch) {
		return dir, nil
	}
	if len(r.PublicKey) != ed25519.PublicKeySize || r.KeyID == "" {
		return "", errors.New("this hub build has no release verification key")
	}
	sums, err := r.fetch(ctx, "SHA256SUMS", 1<<20)
	if err != nil {
		return "", err
	}
	signature, err := r.fetch(ctx, "SHA256SUMS.sig", 4096)
	if err != nil {
		return "", err
	}
	if err := release.VerifyBootstrap(r.PublicKey, r.Release, r.KeyID, sums, bytes.TrimRight(signature, "\n")); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(r.CacheDir, ".fetch-")
	if err != nil {
		if err := os.MkdirAll(r.CacheDir, 0o700); err != nil {
			return "", err
		}
		if staging, err = os.MkdirTemp(r.CacheDir, ".fetch-"); err != nil {
			return "", err
		}
	}
	defer os.RemoveAll(staging)
	digests := map[string]string{}
	for _, name := range nodeCoreArtifacts {
		archiveName := name + "-linux-" + arch + ".tar.gz"
		archive, err := r.fetch(ctx, archiveName, maxNodeArchiveBytes)
		if err != nil {
			return "", err
		}
		if err := release.VerifyChecksumFile(sums, archiveName, archive); err != nil {
			return "", err
		}
		target := filepath.Join(staging, name+"-linux-"+arch)
		digest, err := extractMember(archive, name, target)
		if err != nil {
			return "", fmt.Errorf("%s: %w", archiveName, err)
		}
		digests[name] = digest
	}
	encoded, err := json.Marshal(digests)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, cacheDigestsFile), encoded, 0o600); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", err
	}
	_ = os.RemoveAll(dir)
	if err := os.Rename(staging, dir); err != nil {
		return "", err
	}
	if !cachedComplete(dir, arch) {
		return "", errors.New("cached release files failed verification")
	}
	return dir, nil
}

// cachedComplete re-checks every cached file against the digests recorded
// when it was verified against the signed checksum index.
func cachedComplete(dir, arch string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, cacheDigestsFile))
	if err != nil {
		return false
	}
	var digests map[string]string
	if json.Unmarshal(raw, &digests) != nil {
		return false
	}
	for _, name := range nodeCoreArtifacts {
		digest, err := ArtifactDigest(filepath.Join(dir, name+"-linux-"+arch), false)
		if err != nil || digest != digests[name] {
			return false
		}
	}
	return true
}

func (r *NodeArtifactResolver) fetch(ctx context.Context, name string, limit int64) ([]byte, error) {
	base := r.DownloadBase
	if base == "" {
		repo := r.Repository
		if repo == "" {
			repo = release.DefaultRepository
		}
		base = "https://github.com/" + repo + "/releases/download"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v"+r.Release+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	if r.Token != "" && r.DownloadBase == "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s returned HTTP %d", name, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s exceeds its size limit", name)
	}
	return body, nil
}

// extractMember writes the regular file called name from a release archive
// and returns its SHA-256.
func extractMember(archive []byte, name, target string) (string, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return "", err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("archive has no %s", name)
		}
		if err != nil {
			return "", err
		}
		if header.Name != name {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxNodeArchiveBytes*2 {
			return "", fmt.Errorf("archive member %s is not a regular file", name)
		}
		file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return "", err
		}
		hash := sha256.New()
		_, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(reader, header.Size))
		closeErr := file.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return hex.EncodeToString(hash.Sum(nil)), nil
	}
}
