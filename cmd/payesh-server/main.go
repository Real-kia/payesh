package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Real-kia/payesh/internal/alerts"
	"github.com/Real-kia/payesh/internal/collector"
	"github.com/Real-kia/payesh/internal/connections"
	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/fleet"
	"github.com/Real-kia/payesh/internal/geo"
	installpkg "github.com/Real-kia/payesh/internal/install"
	"github.com/Real-kia/payesh/internal/iptraffic"
	"github.com/Real-kia/payesh/internal/modules"
	"github.com/Real-kia/payesh/internal/monitoring"
	"github.com/Real-kia/payesh/internal/nodehub"
	"github.com/Real-kia/payesh/internal/porttraffic"
	"github.com/Real-kia/payesh/internal/privd"
	"github.com/Real-kia/payesh/internal/traffic"
	"github.com/Real-kia/payesh/internal/transport"
	"github.com/Real-kia/payesh/internal/updater"
	"github.com/Real-kia/payesh/internal/version"
	"github.com/Real-kia/payesh/internal/webtls"
	"github.com/Real-kia/payesh/internal/webupdate"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "ssh-proxy-bridge" {
		os.Exit(runSSHProxyBridge(os.Args[2:]))
	}
	dbPath := flag.String("db", "payesh.db", "SQLite database path")
	listen := flag.String("listen", "127.0.0.1:8787", "local listen address")
	token := flag.String("token", os.Getenv("PAYESH_LOCAL_TOKEN"), "Bearer token for protected local API (or PAYESH_LOCAL_TOKEN)")
	bootstrapSecret := flag.String("bootstrap-secret", os.Getenv("PAYESH_BOOTSTRAP_SECRET"), "one-time owner setup secret; enables browser-session API (or PAYESH_BOOTSTRAP_SECRET)")
	secureCookiesDefault, secureCookiesErr := environmentBool("PAYESH_SECURE_BROWSER_COOKIES", false)
	if secureCookiesErr != nil {
		fmt.Fprintln(os.Stderr, "configure browser cookies:", secureCookiesErr)
		os.Exit(2)
	}
	secureBrowserCookies := flag.Bool("secure-browser-cookies", secureCookiesDefault, "mark browser session cookies Secure; use when this HTTP listener is behind HTTPS (or PAYESH_SECURE_BROWSER_COOKIES)")
	insecureHTTPDefault, insecureHTTPErr := environmentBool("PAYESH_ALLOW_INSECURE_HTTP", false)
	countryLookup, countryLookupErr := environmentBool("PAYESH_COUNTRY_LOOKUP", true)
	if insecureHTTPErr != nil {
		fmt.Fprintln(os.Stderr, "configure public HTTP:", insecureHTTPErr)
		os.Exit(2)
	}
	if countryLookupErr != nil {
		// Flags are cosmetic; a bad value must not keep the hub from starting.
		fmt.Fprintln(os.Stderr, "configure country lookup:", countryLookupErr, "(country flags disabled)")
		countryLookup = false
	}
	allowInsecureHTTP := flag.Bool("allow-insecure-http", insecureHTTPDefault, "allow browser logins over plain HTTP on a public listener until a domain certificate is active (or PAYESH_ALLOW_INSECURE_HTTP)")
	webDir := flag.String("web-dir", envOr("PAYESH_WEB_DIR", defaultWebDir), "built dashboard directory served on non-API paths (or PAYESH_WEB_DIR)")
	tlsDir := flag.String("tls-dir", os.Getenv("PAYESH_TLS_DIR"), "automatic HTTPS state directory (default: tls/ beside the database)")
	trustedProxyCIDRs := flag.String("trusted-proxy-cidrs", os.Getenv("PAYESH_TRUSTED_PROXY_CIDRS"), "comma-separated trusted reverse-proxy IPs/CIDRs for client-address headers")
	nodeListen := flag.String("node-listen", os.Getenv("PAYESH_NODE_LISTEN"), "TLS node transport listen address (default: dashboard bind host on port 9797)")
	nodeTLSCert := flag.String("node-tls-cert", os.Getenv("PAYESH_NODE_TLS_CERT"), "node transport TLS server certificate PEM path")
	nodeTLSKey := flag.String("node-tls-key", os.Getenv("PAYESH_NODE_TLS_KEY"), "node transport TLS server private key PEM path")
	transportURL := flag.String("transport-url", os.Getenv("PAYESH_TRANSPORT_URL"), "public transport URL advertised to nodes (or PAYESH_TRANSPORT_URL)")
	maxJoinCommands := flag.Int("max-open-join-commands", monitoring.DefaultMaxOpenJoins, "maximum open join commands (or PAYESH_MAX_OPEN_JOIN_COMMANDS)")
	maxJoinLinks := flag.Int("max-open-join-links", monitoring.DefaultMaxOpenJoins, "maximum open join links (or PAYESH_MAX_OPEN_JOIN_LINKS)")
	flag.Parse()
	for _, setting := range []struct {
		flagName, envName string
		value             *int
	}{
		{"max-open-join-commands", "PAYESH_MAX_OPEN_JOIN_COMMANDS", maxJoinCommands},
		{"max-open-join-links", "PAYESH_MAX_OPEN_JOIN_LINKS", maxJoinLinks},
	} {
		explicit := false
		flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == setting.flagName })
		if raw := os.Getenv(setting.envName); raw != "" && !explicit {
			value, err := strconv.Atoi(strings.TrimSpace(raw))
			if err != nil {
				fmt.Fprintln(os.Stderr, setting.envName, "must be an integer")
				os.Exit(2)
			}
			*setting.value = value
		}
		if err := monitoring.ValidateOpenJoinLimit(*setting.value); err != nil {
			fmt.Fprintln(os.Stderr, setting.flagName, err)
			os.Exit(2)
		}
	}
	nodeConfig, nodeConfigErr := newNodeTransportConfig(*nodeListen, *nodeTLSCert, *nodeTLSKey)
	if nodeConfigErr != nil {
		fmt.Fprintln(os.Stderr, "configure node transport:", nodeConfigErr)
		os.Exit(2)
	}
	if *bootstrapSecret != "" && !*secureBrowserCookies && !*allowInsecureHTTP && !loopbackListenAddress(*listen) {
		fmt.Fprintln(os.Stderr, "browser-session API requires a loopback listener for HTTP cookies; use --secure-browser-cookies behind HTTPS, or --allow-insecure-http to accept unencrypted public logins")
		os.Exit(2)
	}
	if *tlsDir == "" {
		*tlsDir = filepath.Join(filepath.Dir(*dbPath), "tls")
	}
	httpsManager, httpsErr := webtls.NewManager(*tlsDir)
	if httpsErr != nil {
		fmt.Fprintln(os.Stderr, "configure automatic HTTPS:", httpsErr)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	localServerID := contracts.ServerID(strings.TrimSpace(os.Getenv("PAYESH_SERVER_ID")))
	if localServerID == "" {
		identity, identityErr := collector.LoadOrCreateServerID(filepath.Join(filepath.Dir(*dbPath), "server-id"))
		if identityErr != nil {
			fmt.Fprintln(os.Stderr, "resolve local server identity:", identityErr)
			os.Exit(1)
		}
		localServerID = identity
	}
	store, err := monitoring.OpenStore(ctx, *dbPath, monitoring.StoreOptions{LocalServerID: localServerID, MaxBytes: monitoring.DefaultDatabaseLimit, ManagedPaths: []string{"/var/log/payesh"}, MaxOpenJoinCommands: *maxJoinCommands, MaxOpenJoinLinks: *maxJoinLinks})
	if err != nil {
		fmt.Fprintln(os.Stderr, "open store:", err)
		os.Exit(1)
	}
	alertEngine, alertErr := alerts.NewEngine(store)
	if alertErr != nil {
		fmt.Fprintln(os.Stderr, "create alert engine:", alertErr)
		os.Exit(1)
	}
	processor, processorErr := traffic.NewProcessor(store, alertEngine)
	if processorErr != nil {
		fmt.Fprintln(os.Stderr, "create package-05 processor:", processorErr)
		os.Exit(1)
	}
	store.SetIngestionObserver(processor.ObserveIngestion)
	// Notification credentials are owner-supplied process configuration and
	// stay in memory. Configure delivery before either API mode is selected so
	// bearer-token deployments receive the same alert notifications as browser
	// deployments.
	destinationManager, deliveryQueue := configureAlertDelivery(store, alertEngine, *dbPath, alertDestinationsFromEnvironment())
	if deliveryQueue != nil {
		defer deliveryQueue.Close()
	}
	// Derived traffic/alert work is durable but may be blocked behind a missing
	// sequence predecessor at startup. Keep startup bounded and let the worker
	// retry one bounded queue pass at a time; a deferred stream must not make
	// ready streams wait forever, nor should it make the server exit with raw
	// samples already safely committed.
	postProcessDone := processor.StartPostProcessRetry(ctx, traffic.DefaultPostProcessRetryInterval, func(err error) {
		if ctx.Err() == nil && !errors.Is(err, monitoring.ErrAlertStateConflict) && !monitoring.IsBusyError(err) {
			fmt.Fprintln(os.Stderr, "retry pending sample processing:", err)
		}
	})
	// Rollup buckets are rebuilt in the background, once per dirty bucket,
	// instead of on every ingested sample.
	rollupWorkerDone := make(chan struct{})
	go func() {
		defer close(rollupWorkerDone)
		store.RunRollupWorker(ctx, 30*time.Second, func(err error) {
			if !monitoring.IsBusyError(err) {
				fmt.Fprintln(os.Stderr, "rollup worker:", err)
			}
		})
	}()
	// Server flags come from public lookup services, so the owner can turn
	// them off with PAYESH_COUNTRY_LOOKUP=false. Failures only hide the flag.
	if countryLookup {
		go geo.NewResolver(store, "payesh/"+version.Value).Run(ctx)
	}
	// Older databases keep auto_vacuum off and never shrink; convert them once
	// in the background so startup (and update health checks) are not delayed.
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		result, err := store.CompactIfNeeded(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			fmt.Fprintln(os.Stderr, "database compaction skipped:", err)
		case result.Ran:
			fmt.Fprintf(os.Stderr, "database compacted: %d MB -> %d MB; incremental vacuum enabled\n", result.BeforeBytes>>20, result.AfterBytes>>20)
		}
	}()
	var enrollmentAuthority *transport.CertificateAuthority
	var nodeHub *nodehub.Hub
	connectionsService := connections.NewService()
	if nodeConfig.Enabled() || *bootstrapSecret != "" {
		enrollmentAuthority, err = transport.NewPersistentCertificateAuthority(time.Now().UTC(), store)
		if err != nil {
			fmt.Fprintln(os.Stderr, "configure enrollment authority:", err)
			os.Exit(1)
		}
		nodeHub, err = nodehub.NewHub(enrollmentAuthority, store)
		if err != nil {
			fmt.Fprintln(os.Stderr, "configure node transport hub:", err)
			os.Exit(1)
		}
		nodeHub.Connections = connectionsService
	}
	retentionDone := make(chan struct{})
	go func() {
		defer close(retentionDone)
		prune := func() {
			pruneCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			now := time.Now().UTC()
			refreshErr := store.RefreshServerStates(pruneCtx, now)
			if refreshErr != nil && pruneCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "refresh server states:", refreshErr)
			}
			if livenessErr := evaluateUnreachable(pruneCtx, store, alertEngine, now); livenessErr != nil && pruneCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "evaluate node liveness:", livenessErr)
			}
			if _, sweepErr := store.CancelOrphanedEnrollmentJobs(pruneCtx, now); sweepErr != nil && pruneCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "cancel orphaned enrollment jobs:", sweepErr)
			}
			if _, expireErr := store.ExpireStaleEnrollmentJobs(pruneCtx, now); expireErr != nil && pruneCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "expire enrollment jobs:", expireErr)
			}
			if limitErr := store.EnforceStorageLimit(pruneCtx); limitErr != nil && pruneCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "storage limit:", limitErr)
			}
			if _, pruneErr := store.Prune(pruneCtx, now, monitoring.DefaultRetentionPolicy()); pruneErr != nil && pruneCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "retention prune:", pruneErr)
			}
			if refreshErr == nil && ctx.Err() == nil {
				cleanupCtx, cancelCleanup := context.WithTimeout(ctx, 30*time.Second)
				defer cancelCleanup()
				cleanUpOfflineNodes(cleanupCtx, store, enrollmentAuthority, now)
			}
		}
		// Apply age limits once at startup, then keep the work bounded and
		// low-priority so normal API requests remain responsive.
		prune()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
	var updateWorkerDone <-chan struct{}
	var installWorkerDone <-chan struct{}
	defer func() {
		stop()
		if updateWorkerDone != nil {
			<-updateWorkerDone
		}
		if installWorkerDone != nil {
			<-installWorkerDone
		}
		<-postProcessDone
		<-rollupWorkerDone
		<-retentionDone
		_ = store.Close()
	}()
	var handler http.Handler
	flushTokenActivity := func() error { return nil }
	trafficService, trafficErr := traffic.NewService(store)
	if trafficErr != nil {
		fmt.Fprintln(os.Stderr, "create traffic service:", trafficErr)
		os.Exit(1)
	}
	var updateScheduler *updater.Scheduler
	var installService *fleet.InstallService
	var nodeServer *http.Server
	var nodePorts *nodehub.NodePorts
	if nodeHub != nil {
		nodeServer = &http.Server{Handler: nodeTransportHandler(nodeHub), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: serverErrorLog(os.Stderr)}
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert, NextProtos: []string{"http/1.1"}, GetCertificate: httpsManager.GetCertificate}
		if nodeConfig.CertFile != "" {
			certificate, certErr := tls.LoadX509KeyPair(nodeConfig.CertFile, nodeConfig.KeyFile)
			if certErr != nil {
				fmt.Fprintln(os.Stderr, "node TLS:", certErr)
				os.Exit(1)
			}
			tlsConfig.Certificates = []tls.Certificate{certificate}
			tlsConfig.GetCertificate = nil
		}
		address := *nodeListen
		if address == "" {
			host, _, splitErr := net.SplitHostPort(*listen)
			if splitErr != nil {
				fmt.Fprintln(os.Stderr, "dashboard address:", splitErr)
				os.Exit(2)
			}
			address = net.JoinHostPort(host, nodehub.DefaultNodePort)
		}
		_, originalNodePort, _ := net.SplitHostPort(address)
		nodePorts, err = nodehub.NewNodePorts(filepath.Join(*tlsDir, "node-ports.json"), address, store, func(port string) string {
			if nodeConfig.CertFile == "" && !httpsManager.Active() {
				return ""
			}
			if configured := strings.TrimSpace(*transportURL); configured != "" {
				// Preserve an explicitly advertised proxy port on the original
				// listener. Subsequent changes require matching forwarding rules.
				advertisedPort := port
				if port == originalNodePort {
					if endpoint, parseErr := url.Parse(configured); parseErr == nil {
						advertisedPort = endpoint.Port()
						if advertisedPort == "" {
							advertisedPort = "443"
						}
					}
				}
				return nodehub.NodeURL(configured, advertisedPort)
			}
			if !httpsManager.Active() {
				return ""
			}
			return nodehub.NodeURL("wss://"+httpsManager.Domain()+"/node/v1", port)
		}, func(l net.Listener) {
			fmt.Fprintf(os.Stderr, "payesh node transport listening on %s\n", l.Addr().String())
			go func() {
				if serveErr := nodeServer.Serve(tls.NewListener(l, tlsConfig)); serveErr != nil && serveErr != http.ErrServerClosed && !errors.Is(serveErr, net.ErrClosed) && ctx.Err() == nil {
					fmt.Fprintln(os.Stderr, "node transport:", serveErr)
				}
			}()
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "node transport:", err)
			os.Exit(1)
		}
		defer nodePorts.Close()
		nodeHub.Ports = nodePorts
		if nodeConfig.CertFile != "" {
			nodePorts.CertSHA256 = certificateSHA256(nodeConfig.CertFile)
		}
		nodePorts.Start()
	}
	if *bootstrapSecret != "" {
		updateScheduler = updater.NewScheduler(store, nil)
		installService, err = fleet.NewInstallService(store)
		if err != nil {
			fmt.Fprintln(os.Stderr, "configure installation jobs:", err)
			os.Exit(1)
		}
		// Reuse the root-owned artifacts installed on the hub. An optional
		// artifact directory can override these paths for a staged release, but
		// a normal installer deployment requires no manual server configuration.
		paths := installedArtifactPaths(strings.TrimSpace(os.Getenv("PAYESH_INSTALL_ARTIFACT_DIR")))
		if installArtifactsReady(paths) {
			installService.InstallerPath = paths["payesh-install"]
			installService.Artifacts = paths
			installService.VerifyArtifact = func(name, path string) error {
				_, digestErr := installpkg.ArtifactDigest(path, name == "web-assets")
				return digestErr
			}
			installService.Executor = fleet.SSHInstallerFunc(installpkg.InstallOverSSH)
		}
		installService.DownloadBaseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("PAYESH_PUBLIC_URL")), "/")
		installService.ReleaseVersion = version.Value
		// New servers get the hub's own core release. The root-installed
		// matrix is used while its stamp matches; otherwise the release's
		// signed files are fetched into the hub's own cache.
		installService.NodeArtifacts = &installpkg.NodeArtifactResolver{
			Release:   version.Value,
			MatrixDir: installService.MatrixDir,
			CacheDir:  filepath.Join(filepath.Dir(*dbPath), "release-cache"),
			Token:     os.Getenv("GITHUB_TOKEN"),
		}
		if key, keyErr := base64.RawURLEncoding.DecodeString(modules.ReleaseSigningPublicKey); keyErr == nil && len(key) == ed25519.PublicKeySize && modules.ReleaseSigningKeyID != "" {
			installService.NodeArtifacts.KeyID, installService.NodeArtifacts.PublicKey = modules.ReleaseSigningKeyID, key
		}
		installService.Authority = enrollmentAuthority
		installService.TransportURL = strings.TrimSpace(*transportURL)
		if nodeConfig.CertFile != "" {
			if certPEM, err := os.ReadFile(nodeConfig.CertFile); err == nil {
				installService.HubTrustPEM = certPEM
			}
		}
		installService.ResolveTransport = func() (string, []byte, error) {
			endpoint := nodePorts.URL()
			if endpoint == "" {
				return "", nil, errors.New("enable HTTPS on the hub before installing nodes")
			}
			if nodeConfig.CertFile != "" {
				if len(installService.HubTrustPEM) == 0 {
					return "", nil, errors.New("node TLS trust is unavailable")
				}
				return endpoint, installService.HubTrustPEM, nil
			}
			trustPEM, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt")
			if err != nil {
				return "", nil, fmt.Errorf("read system TLS trust: %w", err)
			}
			return endpoint, trustPEM, nil
		}

		alertService, alertErr := alerts.NewService(store)
		if alertErr != nil {
			fmt.Fprintln(os.Stderr, "create alert service:", alertErr)
			os.Exit(1)
		}
		alertService.Engine = alertEngine
		if starterErr := alertService.EnsureStarterRulesForServers(ctx); starterErr != nil {
			fmt.Fprintln(os.Stderr, "ensure starter alert rules:", starterErr)
			os.Exit(1)
		}
		// Traffic-generated alerts must share the same durable state machine and
		// delivery configuration as the rest of the server's alerts.
		trafficService.Alerts = alertService.Engine
		moduleRegistry, registryErr := modules.TrustRegistryFromEnvironment()
		if registryErr != nil {
			fmt.Fprintln(os.Stderr, "configure module trust registry:", registryErr)
			os.Exit(1)
		}
		moduleManager := &modules.Manager{Store: store, Trust: moduleRegistry, RootDir: moduleRootDir(), LocalServerID: localServerID, CoreVersion: version.Value, LifecycleMu: &sync.RWMutex{}, Remote: nodeHub}
		if socket := strings.TrimSpace(os.Getenv("PAYESH_PRIVD_SOCKET")); socket != "" {
			moduleManager.Executor = privdModuleExecutor{client: privd.Client{SocketPath: socket}}
		}

		go store.RunLocalAddressReporter(ctx, moduleManager.LocalServerID)
		sharedUpdateScope := !webupdate.ManagesDatabase(*dbPath)
		updateScheduler.Executor = &updater.FleetExecutor{
			Store: store, Producer: nodeHub, LocalServerID: moduleManager.LocalServerID,
			Local: updater.ExecutorFunc(func(updateCtx context.Context, execution updater.Execution) error {
				if sharedUpdateScope {
					return &updater.IncompatibleError{Reason: "This instance shares its binaries. Update the managed installation and restart this instance."}
				}
				if !webupdate.Supported("/") {
					return errors.New("signed root update worker is not installed")
				}
				child, found, err := store.GetJob(updateCtx, execution.JobID)
				if err != nil {
					return err
				}
				if !found {
					return updater.ErrUpdateNotFound
				}
				return webupdate.ExecuteLocal(updateCtx, webupdate.DefaultDir, version.Value, execution, child.ExpiresAt)
			}),
		}
		processRuntime := &modules.ProcessRuntime{Context: ctx, Store: store, Root: moduleManager.RootDir, ServerID: moduleManager.LocalServerID, Fallback: moduleManager.Executor}
		moduleManager.Executor = processRuntime
		if err := processRuntime.Restore(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "restore process monitoring:", err)
		}
		moduleService := modules.NewService(moduleManager)
		moduleService.Sources.GitHubToken = os.Getenv("GITHUB_TOKEN")
		moduleService.Catalog = &modules.GitHubCatalog{Sources: moduleService.Sources}
		if err := moduleService.RecoverCoreFirstJobs(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "recover module jobs:", err)
		}
		portTrafficService := porttraffic.NewService(&porttraffic.Manager{Store: store})
		ipTrafficService := iptraffic.NewService(store)
		var cpuControlService interface{ Handler() http.Handler } = unavailableCPUService{}
		if socket := strings.TrimSpace(os.Getenv("PAYESH_CPU_SOCKET")); socket != "" {
			var proxy http.Handler
			var proxyErr error
			if moduleToken := strings.TrimSpace(os.Getenv("PAYESH_CPU_MODULE_TOKEN")); moduleToken != "" {
				proxy, proxyErr = modules.NewAuthenticatedUnixModuleProxy(socket, moduleToken)
			} else {
				proxy, proxyErr = modules.NewUnixModuleProxy(socket)
			}
			if proxyErr != nil {
				fmt.Fprintln(os.Stderr, "configure CPU Controls module:", proxyErr)
				os.Exit(1)
			}
			cpuControlService = handlerService{handler: proxy}
		}
		var bandwidthService interface{ Handler() http.Handler }
		if socket := strings.TrimSpace(os.Getenv("PAYESH_BANDWIDTH_SOCKET")); socket != "" {
			proxy, proxyErr := modules.NewUnixModuleProxy(socket)
			if proxyErr != nil {
				fmt.Fprintln(os.Stderr, "configure bandwidth module:", proxyErr)
				os.Exit(1)
			}
			bandwidthService = handlerService{handler: proxy}
		}
		api, apiErr := fleet.NewAPIWithOptions(store, *bootstrapSecret, fleet.Options{SecureCookies: *secureBrowserCookies, TrustedProxyCIDRs: splitCommaList(*trustedProxyCIDRs), AlertService: alertService, NotificationDestinations: destinationManager, TrafficService: trafficService, ModuleService: moduleService, ProcessMonitoringService: processRuntime, CPUControlService: cpuControlService, BandwidthService: bandwidthService, PortTrafficService: portTrafficService, IPTrafficService: ipTrafficService, ConnectionsService: connectionsService, EnrollmentAuthority: enrollmentAuthority, UpdateScheduler: updateScheduler, SharedUpdateScope: sharedUpdateScope, InstallService: installService, HTTPSSettings: httpsManager.Handler(ctx), NodeTransportSettings: nodePorts.Handler()})
		if apiErr != nil {
			fmt.Fprintln(os.Stderr, "create browser API:", apiErr)
			os.Exit(1)
		}
		handler = api.Handler()
		flushTokenActivity = api.FlushTokenActivity
	} else {
		api, apiErr := monitoring.NewAPI(store, *token)
		if apiErr != nil {
			fmt.Fprintln(os.Stderr, "create local API:", apiErr)
			os.Exit(1)
		}
		// Standalone bearer-token mode exposes the read-only forecast seam too;
		// allowance mutations remain a browser/CSRF operation.
		api.SetTrafficForecastHandler(trafficService.Handler())
		handler = api.Handler()
	}
	if nodeHub != nil {
		browserHandler := handler
		nodeHandler := nodeTransportHandler(nodeHub)
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/node/v1" || r.URL.Path == "/node/bootstrap/v1" {
				if nodePorts.LegacyDashboard() {
					nodeHandler.ServeHTTP(w, r)
				} else {
					http.NotFound(w, r)
				}
				return
			}
			browserHandler.ServeHTTP(w, r)
		})
	}

	if updateScheduler != nil {
		updateWorkerDone = updateScheduler.StartWorker(ctx, updater.DefaultWorkerInterval, func(workerErr error) {
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "update worker:", workerErr)
			}
		})
	}
	if installService != nil {
		installWorkerDone = installService.StartWorker(ctx, 5*time.Second, func(workerErr error) {
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "installation worker:", workerErr)
			}
		})
		go runHousekeeping(ctx, store, installService)
	}

	server := &http.Server{
		Addr:              *listen,
		Handler:           httpsManager.RedirectToHTTPS(withWebAssets(*webDir, handler)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// Live tails are bounded to five minutes by the API. Keep the write
		// deadline above that bound so an idle tail can still return its empty
		// bounded response instead of being closed by net/http first.
		WriteTimeout:   monitoring.MaxLiveTailDuration + time.Minute,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16 << 10,
		ErrorLog:       serverErrorLog(os.Stderr),
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if nodeServer != nil {
			_ = nodeServer.Shutdown(shutdownCtx)
		}
		_ = server.Shutdown(shutdownCtx)
		// Requests have finished; save their batched token activity before
		// the deferred store close.
		if err := flushTokenActivity(); err != nil {
			fmt.Fprintln(os.Stderr, "save API token activity:", err)
		}
	}()

	// Bind before announcing readiness. Apart from surfacing bind errors before
	// the process enters Serve, this makes :0 useful to disposable acceptance
	// runs: the log contains the kernel-selected, race-free endpoint.
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	if _, port, splitErr := net.SplitHostPort(listener.Addr().String()); splitErr == nil {
		httpsManager.Port = port
	}
	if err := httpsManager.EnablePortChanges(listener.Addr().String(), func(extra net.Listener) {
		go func() {
			if err := server.Serve(webtls.NewListener(extra, httpsManager)); err != nil && err != http.ErrServerClosed && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "dashboard port:", err)
			}
		}()
	}); err != nil {
		fmt.Fprintln(os.Stderr, "dashboard ports:", err)
		os.Exit(1)
	}
	dashboardListener := webtls.NewListener(listener, httpsManager)
	defer dashboardListener.Close()
	go httpsManager.RenewLoop(ctx, func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) })
	fmt.Fprintf(os.Stderr, "payesh-server listening on %s\n", listener.Addr().String())
	if status := httpsManager.Status(); status.State == webtls.StateActive {
		fmt.Fprintf(os.Stderr, "HTTPS active for %s on port %s\n", status.Domain, status.HTTPSPort)
	} else if !loopbackListenAddress(*listen) {
		fmt.Fprintln(os.Stderr, "WARNING: the dashboard is served over plain HTTP without encryption; set a domain (payesh domain NAME) to enable HTTPS")
	}
	if err := server.Serve(dashboardListener); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "serve:", err)
		os.Exit(1)
	}
	<-shutdownDone
}

func nodeTransportHandler(hub *nodehub.Hub) http.Handler {
	mux := http.NewServeMux()
	// The TLS handshake may omit a client certificate so a node can perform
	// its one-time bootstrap. The ordinary node route still rejects an
	// anonymous peer in WebSocketHandler before upgrading, and Hub.Open
	// remains authoritative for CA ownership/revocation checks.
	mux.Handle("/node/bootstrap/v1", nodehub.BootstrapWebSocketHandler(hub))
	mux.Handle("/node/v1", nodehub.WebSocketHandler(hub))
	return mux
}

func nodeTransportTLSConfig(certificate tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{certificate},
		// Bootstrap is server-authenticated before a node has a client
		// certificate. Route-level handlers enforce certificates for the
		// ordinary node channel.
		ClientAuth: tls.RequestClientCert,
	}
}

func splitCommaList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return parts
}

type nodeTransportConfig struct {
	Listen   string
	CertFile string
	KeyFile  string
}

func (c nodeTransportConfig) Enabled() bool { return c.Listen != "" }

func newNodeTransportConfig(listen, certFile, keyFile string) (nodeTransportConfig, error) {
	c := nodeTransportConfig{Listen: strings.TrimSpace(listen), CertFile: strings.TrimSpace(certFile), KeyFile: strings.TrimSpace(keyFile)}
	if c.Listen == "" {
		if c.CertFile != "" || c.KeyFile != "" {
			return nodeTransportConfig{}, fmt.Errorf("node TLS certificate/key require --node-listen or PAYESH_NODE_LISTEN")
		}
		return c, nil
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return nodeTransportConfig{}, fmt.Errorf("node transport requires both TLS certificate and key")
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return nodeTransportConfig{}, fmt.Errorf("node listen address is invalid: %w", err)
	}
	return c, nil
}

func loopbackListenAddress(address string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func environmentBool(name string, fallback bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return parsed, nil
}

func installedArtifactPaths(artifactDir string) map[string]string {
	paths := map[string]string{
		"payesh":         "/usr/bin/payesh",
		"payesh-agent":   "/usr/bin/payesh-agent",
		"payesh-privd":   "/usr/bin/payesh-privd",
		"payesh-server":  "/usr/bin/payesh-server",
		"payesh-install": "/usr/bin/payesh-install",
		"web-assets":     "/usr/share/payesh/web-assets",
	}
	if artifactDir == "" {
		return paths
	}
	for name := range paths {
		paths[name] = filepath.Join(artifactDir, name)
	}
	return paths
}

func installArtifactsReady(paths map[string]string) bool {
	// Adding a server installs a node. Hub/standalone artifacts remain in the
	// map for explicit role requests, where the orchestrator reports the exact
	// missing artifact rather than disabling SSH installation altogether.
	for _, name := range []string{"payesh-install", "payesh", "payesh-agent", "payesh-privd"} {
		path := strings.TrimSpace(paths[name])
		if path == "" {
			return false
		}
		if _, err := installpkg.ArtifactDigest(path, false); err != nil {
			return false
		}
	}
	return true
}

// configureAlertDelivery starts the notification queue and connects it to the
// alert engine. Destinations come from the owner-managed encrypted store and
// from environment variables (shown read-only). If the secret key cannot be
// opened, delivery falls back to the environment destinations alone and the
// destinations API is unavailable; the server still starts.
func configureAlertDelivery(store *monitoring.Store, engine *alerts.Engine, dbPath string, environment []alerts.NotificationDestination) (*alerts.DestinationManager, *alerts.DeliveryQueue) {
	engine.PublicURL = strings.TrimSpace(os.Getenv("PAYESH_PUBLIC_URL"))
	vault, err := alerts.OpenVault(filepath.Join(filepath.Dir(dbPath), "notification.key"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "notification destinations are unavailable (secret key):", err)
		if len(environment) == 0 {
			return nil, nil
		}
		queue := alerts.NewDeliveryQueue(alerts.Notifier{}, 2)
		engine.ConfigureDelivery(queue, func(context.Context, contracts.ServerID) []alerts.NotificationDestination {
			return append([]alerts.NotificationDestination(nil), environment...)
		})
		return nil, queue
	}
	manager := alerts.NewDestinationManager(store, vault, environment)
	queue := alerts.NewDeliveryQueue(alerts.Notifier{}, 2)
	queue.Observer = manager.Observe
	engine.ConfigureDelivery(queue, manager.Provider())
	return manager, queue
}

func alertDestinationsFromEnvironment() []alerts.NotificationDestination {
	destinations := make([]alerts.NotificationDestination, 0, 2)
	if endpoint := strings.TrimSpace(os.Getenv("PAYESH_ALERT_WEBHOOK_URL")); endpoint != "" {
		destinations = append(destinations, alerts.NotificationDestination{Kind: "webhook", URL: endpoint, Secret: os.Getenv("PAYESH_ALERT_WEBHOOK_SECRET"), Enabled: true})
	}
	if token := os.Getenv("PAYESH_ALERT_TELEGRAM_TOKEN"); token != "" {
		apiURL := strings.TrimSpace(os.Getenv("PAYESH_ALERT_TELEGRAM_API_URL"))
		if apiURL == "" {
			apiURL = "https://api.telegram.org"
		}
		destinations = append(destinations, alerts.NotificationDestination{Kind: "telegram", URL: apiURL, Secret: token, ChatID: os.Getenv("PAYESH_ALERT_TELEGRAM_CHAT_ID"), Enabled: true})
	}
	return destinations
}

// moduleTrustRegistryFromEnvironment combines the built-in official process
// package anchor with an optional operator-managed signing anchor.
func moduleRootDir() string {
	if dir := strings.TrimSpace(os.Getenv("PAYESH_MODULE_ROOT")); dir != "" {
		return dir
	}
	return "/var/lib/payesh/modules"
}

// unavailableCPUService keeps the documented route honest without linking
// the optional CPU implementation into the base server. The real service is
// supplied only by the future authenticated privileged module host.
type unavailableCPUService struct{}

type handlerService struct{ handler http.Handler }

type privdModuleExecutor struct{ client privd.Client }

func (e privdModuleExecutor) Invoke(ctx context.Context, invocation modules.ModuleInvocation) error {
	return e.client.Invoke(ctx, privd.ModuleInvocation{ServerID: invocation.ServerID, ModuleID: invocation.ModuleID, ModuleVersion: invocation.ModuleVersion, Operation: invocation.Operation, InstallDir: invocation.InstallDir})
}

func (s handlerService) Handler() http.Handler { return s.handler }

func (unavailableCPUService) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":"module_executor_unavailable","message":"CPU Controls requires the authenticated privileged module executor","retryable":false}` + "\n"))
	})
}

// evaluateUnreachable is the liveness side of the package-05 ingestion seam.
// RefreshServerStates persists the heartbeat-derived status; this bounded
// pass turns that status into node-unreachable alert observations so an
// economy-sampling node still gets availability transitions and grouped
// outage suppression.
func evaluateUnreachable(ctx context.Context, store *monitoring.Store, engine *alerts.Engine, at time.Time) error {
	if store == nil || engine == nil || at.IsZero() {
		return fmt.Errorf("liveness evaluator is unavailable")
	}
	cursor := ""
	for pageNumber := 0; pageNumber < 100; pageNumber++ {
		page, err := store.QueryServerPage(ctx, monitoring.MaxPageItems, cursor)
		if err != nil {
			return err
		}
		for _, server := range page.Items {
			// Servers can be enrolled after process startup. Ensure their editable
			// availability rule exists before evaluating the first timeout, even in
			// bearer-token mode where no browser alert service is constructed.
			if err := engine.EnsureStarterRules(ctx, server.ID); err != nil {
				return err
			}
			unreachable, err := store.IsServerUnreachable(ctx, server.ID)
			if err != nil {
				return err
			}
			// A stale duplicate is the same machine as a connected record; the
			// machine is up, so it must not raise (or keep) an outage.
			if server.DuplicateOf != "" {
				unreachable = false
			}
			if _, err := engine.EvaluateUnreachable(ctx, server.ID, at, unreachable); err != nil {
				return err
			}
		}
		if page.NextCursor == "" {
			return nil
		}
		cursor = page.NextCursor
	}
	return fmt.Errorf("server count exceeds liveness evaluation bound")
}

// certificateSHA256 returns the hex SHA-256 of the first certificate in a PEM
// file, or an empty string when it cannot be read.
func certificateSHA256(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return ""
	}
	sum := sha256.Sum256(block.Bytes)
	return hex.EncodeToString(sum[:])
}

func cleanUpOfflineNodes(ctx context.Context, store *monitoring.Store, authority *transport.CertificateAuthority, now time.Time) {
	settings, _, err := store.StorageSettings(ctx)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "offline node cleanup settings:", err)
		}
		return
	}
	if settings.OfflineNodeCleanupHours == 0 {
		return
	}
	for range 10 {
		id, err := store.ExpiredOfflineNode(ctx, now, settings.OfflineNodeCleanupHours)
		if err != nil {
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "offline node cleanup:", err)
			}
			return
		}
		if id == "" {
			return
		}
		remove := func(identity []byte) error {
			return store.DeleteExpiredOfflineNodeWithIdentity(ctx, now, settings.OfflineNodeCleanupHours, id, identity)
		}
		if authority != nil {
			err = authority.RevokeServerForDeletion(id, remove)
		} else {
			err = remove(nil)
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "offline node cleanup:", err)
			}
			return
		}
		fmt.Fprintln(os.Stderr, "offline node cleanup: deleted", id)
	}
}

// runHousekeeping removes what the hub created for joins and relays once it
// is no longer needed: expired download bundles and join scripts, expired
// installation credentials, and relay access a node has not used for the
// configured number of days (Settings > Storage).
func runHousekeeping(ctx context.Context, store *monitoring.Store, installService *fleet.InstallService) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := time.Now().UTC()
		installService.SweepExpired(now)
		runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if err := store.PruneExpiredRelayGrants(runCtx, now); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "relay cleanup:", err)
		}
		if settings, _, err := store.StorageSettings(runCtx); err == nil {
			if removed, err := store.PruneUnusedRelayGrants(runCtx, now, settings.RelayCleanupDays); err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "relay cleanup:", err)
			} else if removed > 0 {
				fmt.Fprintf(os.Stderr, "relay cleanup: removed %d unused relay credential(s)\n", removed)
			}
		}
		cancel()
	}
}
