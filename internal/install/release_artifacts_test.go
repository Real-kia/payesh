package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Real-kia/payesh/internal/release"
)

// elfBytes returns a minimal ELF header for machine, tagged so two releases
// produce different files.
func elfBytes(machine elf.Machine, tag string) []byte {
	header := make([]byte, 64)
	copy(header, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(header[16:], 2)
	binary.LittleEndian.PutUint16(header[18:], uint16(machine))
	binary.LittleEndian.PutUint32(header[20:], 1)
	binary.LittleEndian.PutUint16(header[52:], 64)
	return append(header, []byte(tag)...)
}

func tarGzMember(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// signedReleaseServer publishes release's linux/amd64 node archives with a
// signed checksum index, as GitHub release downloads do.
func signedReleaseServer(t *testing.T, version string, priv ed25519.PrivateKey, tamper bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	files := map[string][]byte{}
	var lines []string
	for _, name := range nodeCoreArtifacts {
		archive := tarGzMember(t, name, elfBytes(elf.EM_X86_64, name+"@"+version))
		archiveName := name + "-linux-amd64.tar.gz"
		sum := sha256.Sum256(archive)
		lines = append(lines, hex.EncodeToString(sum[:])+"  "+archiveName)
		if tamper && name == "payesh-agent" {
			archive = tarGzMember(t, name, elfBytes(elf.EM_X86_64, "tampered"))
		}
		files[archiveName] = archive
	}
	sort.Strings(lines)
	sums := []byte(strings.Join(lines, "\n") + "\n")
	payload, err := release.BootstrapPayload(version, "release-test", sums)
	if err != nil {
		t.Fatal(err)
	}
	files["SHA256SUMS"] = sums
	files["SHA256SUMS.sig"] = []byte(base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, payload)))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/v"+version+"/")]
		if !ok || !strings.HasPrefix(r.URL.Path, "/v"+version+"/") {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func staleMatrix(t *testing.T, stamp string) string {
	t.Helper()
	matrix := t.TempDir()
	for _, name := range nodeCoreArtifacts {
		if err := os.WriteFile(filepath.Join(matrix, name+"-linux-amd64"), elfBytes(elf.EM_X86_64, name+"@"+stamp), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if stamp != "" {
		if err := os.WriteFile(filepath.Join(matrix, "VERSION"), []byte(stamp+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return matrix
}

func TestNodeArtifactsUseMatrixOnlyWhenStampMatches(t *testing.T) {
	matrix := staleMatrix(t, "0.9.29")
	resolver := &NodeArtifactResolver{Release: "0.9.29", MatrixDir: matrix, CacheDir: t.TempDir(), DownloadBase: "http://127.0.0.1:1"}
	resolved, err := resolver.Select(context.Background(), filepath.Join(matrix, "payesh-install-linux-amd64"), nil, "amd64", "node", acceptArtifact)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Version != "0.9.29" || resolved.Paths["payesh-agent"] != filepath.Join(matrix, "payesh-agent-linux-amd64") {
		t.Fatalf("unexpected selection: %+v", resolved)
	}
}

func TestNodeArtifactsRefreshStaleMatrixFromSignedRelease(t *testing.T) {
	public, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server, requests := signedReleaseServer(t, "0.9.29", priv, false)
	for _, stamp := range []string{"0.9.26", ""} {
		t.Run("stamp="+stamp, func(t *testing.T) {
			matrix := staleMatrix(t, stamp)
			resolver := &NodeArtifactResolver{Release: "0.9.29", MatrixDir: matrix, CacheDir: t.TempDir(), DownloadBase: server.URL, KeyID: "release-test", PublicKey: public, Client: server.Client()}
			resolved, err := resolver.Select(context.Background(), filepath.Join(matrix, "payesh-install-linux-amd64"), nil, "amd64", "node", acceptArtifact)
			if err != nil {
				t.Fatal(err)
			}
			if resolved.Version != "0.9.29" {
				t.Fatalf("version %q", resolved.Version)
			}
			for _, name := range nodeCoreArtifacts {
				body, err := os.ReadFile(resolved.Paths[name])
				if err != nil || !bytes.HasSuffix(body, []byte(name+"@0.9.29")) {
					t.Fatalf("%s is not the 0.9.29 release file: %q %v", name, body, err)
				}
			}
			before := requests.Load()
			if _, err := resolver.Select(context.Background(), filepath.Join(matrix, "payesh-install-linux-amd64"), nil, "amd64", "node", acceptArtifact); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != before {
				t.Fatal("verified cache was not reused")
			}
		})
	}
}

func TestNodeArtifactsFailClearlyWhenReleaseCannotBeFetched(t *testing.T) {
	public, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tampered, _ := signedReleaseServer(t, "0.9.29", priv, true)
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	forged, _ := signedReleaseServer(t, "0.9.29", otherKey, false)
	for name, base := range map[string]string{"offline": "http://127.0.0.1:1", "tampered": tampered.URL, "forged": forged.URL} {
		t.Run(name, func(t *testing.T) {
			matrix := staleMatrix(t, "0.9.26")
			resolver := &NodeArtifactResolver{Release: "0.9.29", MatrixDir: matrix, CacheDir: t.TempDir(), DownloadBase: base, KeyID: "release-test", PublicKey: public}
			_, err := resolver.Select(context.Background(), filepath.Join(matrix, "payesh-install-linux-amd64"), nil, "amd64", "node", acceptArtifact)
			if !errors.Is(err, ErrNodeArtifactsStale) || !strings.Contains(err.Error(), "the hub runs 0.9.29 but its linux/amd64 node files are 0.9.26") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNodeArtifactsOnDevelopmentHubReportMatrixStamp(t *testing.T) {
	matrix := staleMatrix(t, "0.9.26")
	resolver := &NodeArtifactResolver{Release: "0.9.29-dev.abc", MatrixDir: matrix, CacheDir: t.TempDir()}
	resolved, err := resolver.Select(context.Background(), filepath.Join(matrix, "payesh-install-linux-amd64"), nil, "amd64", "node", acceptArtifact)
	if err != nil || resolved.Version != "0.9.26" {
		t.Fatalf("unexpected result: %+v %v", resolved, err)
	}
}
