package modules

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Real-kia/payesh/internal/contracts"
)

// fakeReleases serves a GitHub-shaped release list where each release signs
// the module with min_core equal to the release, as real releases do.
func fakeReleases(t *testing.T, service *Service, priv ed25519.PrivateKey, moduleID, arch string, releases ...string) {
	t.Helper()
	files := map[string][]byte{}
	var baseURL string
	var list []map[string]any
	for _, release := range releases {
		archive := buildTarGz(t, []tarEntry{{name: "bin/" + moduleID, typeflag: tar.TypeReg, body: []byte("binary-" + release)}})
		manifest, _ := signedManifest(t, priv, moduleID, archive)
		manifest.MinCore = release
		sig := resignManifest(t, priv, manifest)
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		base := moduleID + "-linux-" + arch
		assets := []map[string]string{}
		for name, data := range map[string][]byte{base + ".tar.gz": archive, base + ".manifest.json": raw, base + ".manifest.sig": []byte(sig)} {
			files["v"+release+"/"+name] = data
			assets = append(assets, map[string]string{"name": name, "browser_download_url": "BASE/v" + release + "/" + name})
		}
		list = append(list, map[string]any{"tag_name": "v" + release, "assets": assets})
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fix := func(value any) any {
			encoded, _ := json.Marshal(value)
			var decoded any
			json.Unmarshal([]byte(strings.ReplaceAll(string(encoded), "BASE", baseURL)), &decoded)
			return decoded
		}
		path := r.URL.Path
		for _, repo := range []string{"/repos/example/packages/", "/repos/Real-kia/payesh/"} {
			if strings.HasPrefix(path, repo) {
				path = "/repos/example/packages/" + strings.TrimPrefix(path, repo)
			}
		}
		switch {
		case path == "/repos/example/packages/contents/"+CatalogPath:
			catalog, err := os.ReadFile("../../" + CatalogPath)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Write(catalog)
		case path == "/repos/example/packages/releases":
			json.NewEncoder(w).Encode(fix(list))
		case strings.HasPrefix(path, "/repos/example/packages/releases/tags/"):
			tag := strings.TrimPrefix(path, "/repos/example/packages/releases/tags/")
			for _, release := range list {
				if release["tag_name"] == tag {
					json.NewEncoder(w).Encode(fix(release))
					return
				}
			}
			http.NotFound(w, r)
		default:
			if data, ok := files[strings.TrimPrefix(r.URL.Path, "/")]; ok {
				w.Write(data)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	baseURL = remote.URL
	service.Sources.Client = remote.Client()
	service.Sources.GitHubAPI = remote.URL
}

func installFromGitHub(t *testing.T, service *Service, server contracts.Server, key, version string) *httptest.ResponseRecorder {
	t.Helper()
	source := PackageSource{Kind: "github", Location: "example/packages", Version: version}
	return doJSON(t, service.Handler(), http.MethodPost, "/api/v1/servers/"+string(server.ID)+"/modules/port-traffic/install", lifecycleRequest{IdempotencyKey: key, Source: &source})
}

func TestLatestChoosesNewestReleaseTheCoreCanRun(t *testing.T) {
	service, priv, server := newTestService(t)
	service.Manager.CoreVersion = "0.9.26"
	fakeReleases(t, service, priv, "port-traffic", server.Architecture, "0.9.29", "0.9.26", "0.9.20")
	result := installFromGitHub(t, service, server, "latest-compatible", "latest")
	if result.Code != http.StatusOK {
		t.Fatalf("install: %d %s", result.Code, result.Body.String())
	}
	installed, err := os.ReadFile(filepath.Join(service.Manager.RootDir, string(server.ID), "port-traffic", "active", "bin", "port-traffic"))
	if err != nil || !bytes.Equal(installed, []byte("binary-0.9.26")) {
		t.Fatalf("installed %q, want the v0.9.26 release: %v", installed, err)
	}
}

func TestLatestReportsCoreTooOldWhenNoReleaseFits(t *testing.T) {
	service, priv, server := newTestService(t)
	service.Manager.CoreVersion = "0.9.10"
	fakeReleases(t, service, priv, "port-traffic", server.Architecture, "0.9.29", "0.9.26")
	result := installFromGitHub(t, service, server, "too-old", "")
	if result.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d %s", result.Code, result.Body.String())
	}
	var body contracts.Error
	if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != CodeCoreTooOld || body.Fields["node_core"] != "0.9.10" || body.Fields["required_core"] != "0.9.29" || body.Fields["latest_compatible_module"] != "" {
		t.Fatalf("unexpected error: %+v", body)
	}
	if _, present := body.Fields["latest_compatible_module"]; !present {
		t.Fatal("latest_compatible_module must always be present")
	}
	installation, err := service.Store.GetModuleInstallation(context.Background(), server.ID, "port-traffic")
	if err != nil || installation.Revision != 0 {
		t.Fatalf("an incompatible request must not record any module state: %+v %v", installation, err)
	}
}

func TestPinnedReleaseNamesNewestCompatibleRelease(t *testing.T) {
	service, priv, server := newTestService(t)
	service.Manager.CoreVersion = "0.9.27-dev.53b0a7d"
	fakeReleases(t, service, priv, "port-traffic", server.Architecture, "0.9.29", "0.9.26")
	result := installFromGitHub(t, service, server, "pinned", "0.9.29")
	if result.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d %s", result.Code, result.Body.String())
	}
	var body contracts.Error
	if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != CodeCoreTooOld || body.Fields["latest_compatible_module"] != "0.1.0" || body.Fields["latest_compatible_release"] != "v0.9.26" || body.Fields["module_release"] != "0.9.29" {
		t.Fatalf("unexpected error: %+v", body)
	}
}

func TestCheckCoreRangeReportsTooNew(t *testing.T) {
	manifest := contracts.ModuleManifest{ModuleID: "port-traffic", MinCore: "0.9.0", MaxCore: "0.9.20"}
	err := CheckCoreRange(manifest, "0.9.29")
	incompatible, ok := err.(*CoreCompatibilityError)
	if !ok || incompatible.Code != CodeCoreTooNew || incompatible.Fields()["max_core"] != "0.9.20" {
		t.Fatalf("unexpected result: %v", err)
	}
	if err := CheckCoreRange(manifest, "0.9.20"); err != nil {
		t.Fatalf("boundary must be compatible: %v", err)
	}
}

func TestCatalogListsServersThatCannotRunNewestRelease(t *testing.T) {
	service, priv, server := newTestService(t)
	service.Manager.CoreVersion = "0.9.26"
	fakeReleases(t, service, priv, "port-traffic", server.Architecture, "0.9.29", "0.9.26")
	service.Catalog = &GitHubCatalog{Sources: service.Sources}
	result := doJSON(t, service.Handler(), http.MethodGet, "/api/v1/modules", nil)
	if result.Code != http.StatusOK {
		t.Fatalf("catalog: %d %s", result.Code, result.Body.String())
	}
	var body CatalogResult
	if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, item := range body.Items {
		if item.ID != "port-traffic" {
			if item.CoreCompatibility != nil {
				t.Fatalf("%s has no published release but was annotated", item.ID)
			}
			continue
		}
		compatibility := item.CoreCompatibility
		if compatibility == nil || compatibility.LatestRelease != "v0.9.29" || compatibility.RequiredCore != "0.9.29" || len(compatibility.IncompatibleServers) != 1 {
			t.Fatalf("unexpected compatibility: %+v", compatibility)
		}
		row := compatibility.IncompatibleServers[0]
		if row.ServerID != server.ID || row.CoreVersion != "0.9.26" || row.Code != CodeCoreTooOld || row.LatestCompatibleRelease != "v0.9.26" {
			t.Fatalf("unexpected incompatible server: %+v", row)
		}
		return
	}
	t.Fatal("port-traffic missing from catalog")
}
