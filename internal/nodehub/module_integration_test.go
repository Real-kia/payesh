package nodehub

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/modules"
	"github.com/Real-kia/payesh/internal/monitoring"
	"github.com/Real-kia/payesh/internal/privd"
	"github.com/Real-kia/payesh/internal/transport"
	"github.com/Real-kia/payesh/internal/trust"
)

type testNodeModuleExecutor struct{ helper *privd.Server }

func (e testNodeModuleExecutor) Invoke(ctx context.Context, invocation modules.ModuleInvocation) error {
	return e.helper.InvokeNodeModule(ctx, privd.ModuleInvocation(invocation))
}

func TestRemoteModuleLifecycleAndIPTraffic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := monitoring.OpenStore(ctx, ":memory:", monitoring.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	nodeStore, err := monitoring.OpenStore(ctx, ":memory:", monitoring.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer nodeStore.Close()
	server := contracts.Server{ID: "server-remote-modules-01", Name: "Module node", Role: "node", Architecture: "amd64", Platform: "linux", Version: "0.9.25",
		Capabilities:    []string{"actions", "nftables-counters", contracts.NodeModulesCapability, contracts.IPTrafficCapability, transport.MigrationCapability},
		ConnectionState: "never-connected", FreshnessState: "unknown"}
	for _, db := range []*monitoring.Store{store, nodeStore} {
		if err := db.EnsureServer(ctx, server); err != nil {
			t.Fatal(err)
		}
	}

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const keyID = "test-node-module"
	registry, err := trust.NewRegistry(trust.Anchor{KeyID: keyID, PublicKey: public})
	if err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("", "pm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket := filepath.Join(socketDir, "privd.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	root := t.TempDir()
	node := &modules.Manager{Store: nodeStore, Trust: registry, RootDir: root, LocalServerID: server.ID}
	helper, err := privd.NewServer(privd.Config{SocketPath: socket, ModuleRoot: root,
		Modules:       map[string]privd.ModuleSpec{"ip-traffic": {UnitTemplate: "payesh-ip-traffic@%s.service", BinaryName: "ip-traffic"}},
		NodeLifecycle: node.ExecuteNodeAction, RunCommand: func(context.Context, string, ...string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	node.Executor = testNodeModuleExecutor{helper}
	go helper.Serve(listener)

	now := time.Now().UTC()
	ca, err := transport.NewCertificateAuthority(now)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := ca.IssueEnrollment(server.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := ca.Enroll(&enrollment, enrollment.Token, now)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := NewHub(ca, store)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, keyPEM, err := disposableServerCertificate()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	wsServer := httptest.NewUnstartedServer(WebSocketHandler(hub))
	wsServer.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS13}
	wsServer.StartTLS()
	defer wsServer.Close()
	spool, err := transport.OpenSpool(filepath.Join(t.TempDir(), "spool"), transport.MaxSpoolBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Use a mismatched payload ID to verify the authenticated connection
	// supplies the identity used for storage.
	row := contracts.IPTrafficObservation{ServerID: "server-other-node-0001", IP: "192.0.2.1", Family: "ipv4", Generation: "test", Continuity: "continuous", ObservedAt: now, RxBps: 30, RxBytes: 500}
	snapshot := contracts.IPTrafficSnapshot{ObservedAt: now, Observations: []contracts.IPTrafficObservation{row}}
	previous := row
	previous.ObservedAt, previous.RxBps = now.Add(-15*time.Second), 10
	if err := store.UpsertIPTrafficObservations(ctx, server.ID, []monitoring.IPTrafficObservation{previous}); err != nil {
		t.Fatal(err)
	}
	agent := &transport.AgentClient{URL: "wss" + strings.TrimPrefix(wsServer.URL, "https") + "/node/v1", Identity: identity, TrustPEM: certPEM, Spool: spool,
		Hello:               contracts.Hello{Version: server.Version, ProtocolMin: "v1", ProtocolMax: "v1", Architecture: server.Architecture, Platform: server.Platform, Capabilities: server.Capabilities},
		ModuleActionHandler: privd.Client{SocketPath: socket}.ExecuteModule,
		IPTrafficSnapshot:   func() (contracts.IPTrafficSnapshot, error) { return snapshot, nil },
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx, make(chan contracts.SampleBatch)) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	for {
		current, err := store.ListIPTrafficObservations(ctx, server.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(current) == 1 && current[0].RxBps == 30 && current[0].ServerID == server.ID {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for node IP traffic")
		case <-time.After(25 * time.Millisecond):
		}
	}
	window, err := store.QueryIPTrafficObservations(ctx, server.ID, now.Add(-time.Minute))
	if err != nil || len(window) != 1 || window[0].RxBps != 20 || window[0].RxBytes != 500 {
		t.Fatalf("window = %+v, %v", window, err)
	}

	archive, size := testModuleArchive(t)
	sum := sha256.Sum256(archive)
	manifest := contracts.ModuleManifest{Format: contracts.ModuleManifestFormat, ModuleID: "ip-traffic", ModuleVersion: "0.1.0", MinCore: server.Version,
		ProtocolMin: "v1", ProtocolMax: "v1", OS: "linux", Architecture: "amd64", CompressedBytes: uint64(len(archive)),
		UnpackedBytes: size, SHA256: hex.EncodeToString(sum[:]), SigningKeyID: keyID, CreatedAt: now, RequiredPrivileges: []string{"nftables-counters"}}
	_, signature, err := trust.Sign(private, manifest)
	if err != nil {
		t.Fatal(err)
	}
	service := modules.NewService(&modules.Manager{Store: store, Trust: registry, Remote: hub})
	var revision uint64
	for _, transition := range []struct {
		action string
		state  contracts.ModuleState
	}{
		{"install", contracts.ModuleInstalledDisabled}, {"enable", contracts.ModuleEnabled},
		{"disable", contracts.ModuleInstalledDisabled}, {"remove", contracts.ModuleUnavailable},
	} {
		body := struct {
			Key       string                    `json:"idempotency_key"`
			Revision  uint64                    `json:"expected_revision,string"`
			Manifest  *contracts.ModuleManifest `json:"manifest,omitempty"`
			Signature string                    `json:"manifest_signature_b64,omitempty"`
			Archive   []byte                    `json:"archive_base64,omitempty"`
		}{Key: transition.action, Revision: revision}
		if transition.action == "install" {
			body.Manifest, body.Signature, body.Archive = &manifest, signature, archive
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/servers/"+string(server.ID)+"/modules/ip-traffic/"+transition.action, bytes.NewReader(encoded)).WithContext(ctx)
		result := httptest.NewRecorder()
		service.Handler().ServeHTTP(result, request)
		if result.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", transition.action, result.Code, result.Body)
		}
		var installation contracts.ModuleInstallation
		if err := json.Unmarshal(result.Body.Bytes(), &installation); err != nil || installation.State != transition.state || installation.Revision <= revision {
			t.Fatalf("%s = %+v, %v", transition.action, installation, err)
		}
		page, err := store.QueryServerPage(ctx, 10, "")
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("fleet page = %+v, %v", page, err)
		}
		module, deployed := page.Items[0].Modules["ip-traffic"]
		if deployed != (transition.action != "remove") || (deployed && module.State != transition.state) {
			t.Fatalf("fleet module after %s = %+v", transition.action, page.Items[0].Modules)
		}
		replay := httptest.NewRecorder()
		service.Handler().ServeHTTP(replay, httptest.NewRequest(http.MethodPost, request.URL.Path, bytes.NewReader(encoded)).WithContext(ctx))
		if replay.Code != result.Code || replay.Body.String() != result.Body.String() {
			t.Fatalf("%s replay = %d %s", transition.action, replay.Code, replay.Body)
		}
		revision = installation.Revision
	}
}

func testModuleArchive(t *testing.T) ([]byte, uint64) {
	t.Helper()
	// Incompressible data forces the archive to span several WebSocket frames.
	binary := make([]byte, contracts.MaxEnvelopeBytes+4096)
	if _, err := rand.Read(binary); err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	z := gzip.NewWriter(&buffer)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: "bin/ip-traffic", Mode: 0755, Size: int64(len(binary))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes(), uint64(len(binary))
}
