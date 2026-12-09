package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Real-kia/payesh/internal/auth"
	"github.com/Real-kia/payesh/internal/contracts"
)

const (
	// maxReleaseCandidates bounds how far back "latest" looks for a module
	// release an older core can run.
	maxReleaseCandidates = 30
	releaseListTTL       = 5 * time.Minute
	releaseListFailTTL   = time.Minute
)

// ReleaseResolver chooses the module release a server can actually run. It
// caches the GitHub release list briefly and each release's module manifests
// indefinitely, because a published release's files never change.
type ReleaseResolver struct {
	Sources SourceLoader
	Now     func() time.Time

	mu        sync.Mutex
	lists     map[string]releaseList
	manifests map[string]manifestEntry
}

type releaseList struct {
	fetched  time.Time
	releases []githubRelease
	err      error
}

type manifestEntry struct {
	manifest contracts.ModuleManifest
	missing  bool
}

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name        string `json:"name"`
		URL         string `json:"url"`
		DownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// Candidate is one published module release and its signed manifest.
type Candidate struct {
	Release  string
	Manifest contracts.ModuleManifest
}

func (r *ReleaseResolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Latest returns the newest published release that carries the module for
// arch, regardless of whether any server can run it.
func (r *ReleaseResolver) Latest(ctx context.Context, repo, moduleID, arch string) (Candidate, error) {
	var found Candidate
	err := r.walk(ctx, repo, moduleID, arch, func(candidate Candidate) bool {
		found = candidate
		return true
	})
	if err == nil && found.Release == "" {
		err = fmt.Errorf("no published release carries %s for linux/%s", moduleID, arch)
	}
	return found, err
}

// Resolve returns a pinned GitHub source for the newest module release whose
// signed manifest passes accept. When none does, it returns the newest
// release's CoreCompatibilityError (with no compatible release named), or the
// newest release's other rejection.
func (r *ReleaseResolver) Resolve(ctx context.Context, repo, moduleID, arch string, accept func(contracts.ModuleManifest) error) (PackageSource, Candidate, error) {
	var chosen Candidate
	var firstErr error
	var firstCore *CoreCompatibilityError
	err := r.walk(ctx, repo, moduleID, arch, func(candidate Candidate) bool {
		rejected := accept(candidate.Manifest)
		if rejected == nil {
			chosen = candidate
			return true
		}
		var core *CoreCompatibilityError
		if errors.As(rejected, &core) && firstCore == nil {
			core.ModuleRelease = candidate.Release
			firstCore = core
		}
		if firstErr == nil {
			firstErr = rejected
		}
		return false
	})
	if err != nil {
		return PackageSource{}, Candidate{}, err
	}
	if chosen.Release != "" {
		return PackageSource{Kind: "github", Location: repo, Version: chosen.Release}, chosen, nil
	}
	if firstCore != nil {
		return PackageSource{}, Candidate{}, firstCore
	}
	if firstErr != nil {
		return PackageSource{}, Candidate{}, firstErr
	}
	return PackageSource{}, Candidate{}, fmt.Errorf("no published release carries %s for linux/%s", moduleID, arch)
}

// walk visits module releases newest first until visit returns true.
func (r *ReleaseResolver) walk(ctx context.Context, repo, moduleID, arch string, visit func(Candidate) bool) error {
	if repo == "" {
		repo = "Real-kia/payesh"
	}
	if !repositoryPattern.MatchString(repo) {
		return errors.New("GitHub repository must be owner/repository")
	}
	releases, err := r.releases(ctx, repo)
	if err != nil {
		return err
	}
	for _, release := range releases {
		manifest, ok, err := r.manifest(ctx, repo, release, moduleID, arch)
		if err != nil {
			return err
		}
		if ok && visit(Candidate{Release: release.TagName, Manifest: manifest}) {
			return nil
		}
	}
	return nil
}

func (r *ReleaseResolver) releases(ctx context.Context, repo string) ([]githubRelease, error) {
	r.mu.Lock()
	cached, ok := r.lists[repo]
	r.mu.Unlock()
	if ok && cached.err == nil && r.now().Sub(cached.fetched) < releaseListTTL {
		return cached.releases, nil
	}
	if ok && cached.err != nil && r.now().Sub(cached.fetched) < releaseListFailTTL {
		return nil, cached.err
	}
	releases, err := r.fetchReleases(ctx, repo)
	r.mu.Lock()
	if r.lists == nil {
		r.lists = make(map[string]releaseList)
	}
	r.lists[repo] = releaseList{fetched: r.now(), releases: releases, err: err}
	r.mu.Unlock()
	return releases, err
}

func (r *ReleaseResolver) fetchReleases(ctx context.Context, repo string) ([]githubRelease, error) {
	api := r.Sources.GitHubAPI
	if api == "" {
		api = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/releases?per_page=%d", api, repo, maxReleaseCandidates), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if r.Sources.GitHubToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.Sources.GitHubToken)
	}
	resp, err := r.Sources.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub release list returned HTTP %d", resp.StatusCode)
	}
	var all []githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&all); err != nil {
		return nil, err
	}
	releases := make([]githubRelease, 0, len(all))
	for _, release := range all {
		if release.Draft || release.Prerelease || !sourceVersionPattern.MatchString(release.TagName) {
			continue
		}
		if _, err := parseSemver(strings.TrimPrefix(release.TagName, "v")); err != nil {
			continue
		}
		releases = append(releases, release)
	}
	sort.SliceStable(releases, func(i, j int) bool {
		order, _ := CompareCoreVersions(strings.TrimPrefix(releases[i].TagName, "v"), strings.TrimPrefix(releases[j].TagName, "v"))
		return order > 0
	})
	return releases, nil
}

func (r *ReleaseResolver) manifest(ctx context.Context, repo string, release githubRelease, moduleID, arch string) (contracts.ModuleManifest, bool, error) {
	key := repo + "@" + release.TagName + "/" + moduleID + "-linux-" + arch
	r.mu.Lock()
	cached, ok := r.manifests[key]
	r.mu.Unlock()
	if ok {
		return cached.manifest, !cached.missing, nil
	}
	name := moduleID + "-linux-" + arch + ".manifest.json"
	location := ""
	for _, asset := range release.Assets {
		if asset.Name == name {
			location = asset.DownloadURL
			if r.Sources.GitHubToken != "" {
				location = asset.URL
			}
			break
		}
	}
	entry := manifestEntry{missing: true}
	if location != "" {
		raw, err := r.Sources.read(ctx, "github", location, 1<<20)
		if err != nil {
			return contracts.ModuleManifest{}, false, fmt.Errorf("read %s from %s: %w", name, release.TagName, err)
		}
		var manifest contracts.ModuleManifest
		if json.Unmarshal(raw, &manifest) == nil && manifest.Validate() == nil && manifest.ModuleID == moduleID && manifest.Architecture == arch {
			entry = manifestEntry{manifest: manifest}
		}
	}
	r.mu.Lock()
	if r.manifests == nil {
		r.manifests = make(map[string]manifestEntry)
	}
	if len(r.manifests) > 4096 {
		clear(r.manifests)
	}
	r.manifests[key] = entry
	r.mu.Unlock()
	return entry.manifest, !entry.missing, nil
}

// annotateCompatibility adds each catalog entry's core requirement and the
// servers, within the caller's scope, whose core cannot run the newest
// release. Failures leave the entry unannotated rather than failing the list.
func (s *Service) annotateCompatibility(r *http.Request, items []contracts.ModuleCatalogEntry) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	servers, err := s.Store.ListServers(ctx, 1000)
	if err != nil {
		return
	}
	visible := servers[:0]
	for _, server := range servers {
		if server.Version != "" && server.Architecture != "" && auth.AllowedServer(r, string(server.ID)) {
			visible = append(visible, server)
		}
	}
	resolver := s.resolver()
	for index := range items {
		item := &items[index]
		entry, known := Lookup(item.ID)
		if !known || (item.InstallSupported != nil && !*item.InstallSupported) {
			continue
		}
		repo := item.Repository
		latestByArch := map[string]Candidate{}
		latest := func(arch string) (Candidate, bool) {
			if candidate, ok := latestByArch[arch]; ok {
				return candidate, candidate.Release != ""
			}
			candidate, err := resolver.Latest(ctx, repo, item.ID, arch)
			if err != nil {
				candidate = Candidate{}
			}
			latestByArch[arch] = candidate
			return candidate, candidate.Release != ""
		}
		var compatibility *contracts.ModuleCoreCompatibility
		for _, arch := range []string{"amd64", "arm64"} {
			if candidate, ok := latest(arch); ok {
				compatibility = &contracts.ModuleCoreCompatibility{LatestRelease: candidate.Release, RequiredCore: candidate.Manifest.MinCore, MaxCore: candidate.Manifest.MaxCore, IncompatibleServers: []contracts.ModuleIncompatibleServer{}}
				break
			}
		}
		if compatibility == nil {
			continue
		}
		for _, server := range visible {
			candidate, ok := latest(server.Architecture)
			if !ok {
				continue
			}
			core := s.coreVersion(server)
			var incompatible *CoreCompatibilityError
			if !errors.As(CheckCoreRange(candidate.Manifest, core), &incompatible) {
				continue
			}
			row := contracts.ModuleIncompatibleServer{ServerID: server.ID, ServerName: server.Name, CoreVersion: core, Code: incompatible.Code, RequiredCore: candidate.Manifest.MinCore}
			subject := server
			subject.Version = core
			if _, fit, err := resolver.Resolve(ctx, repo, item.ID, server.Architecture, func(manifest contracts.ModuleManifest) error {
				return validateManifestPolicy(manifest, entry, subject, s.Manager.now())
			}); err == nil {
				row.LatestCompatibleModule, row.LatestCompatibleRelease = fit.Manifest.ModuleVersion, fit.Release
			}
			compatibility.IncompatibleServers = append(compatibility.IncompatibleServers, row)
		}
		item.CoreCompatibility = compatibility
	}
}
