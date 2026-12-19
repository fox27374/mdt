package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/consulsync"
	"gnmic-monitor/kube"
	"gnmic-monitor/netbox"
	"gnmic-monitor/podman"
	"gnmic-monitor/settings"
)

// env reads an environment variable, returning def if unset.
func env(key, def string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return def
}

// defaultHostSpecs returns the HOSTS and CONTAINER_EXPORTERS values. The podman defaults need LOCAL_HOST_NAME
// (compose.yaml sets it; the k8s manifest does not, so there the empty values skip the host and container checks).
// Explicit values win. CONTAINER_EXPORTERS defaults to the local podman-exporter only when LOCAL_CONTAINER_EXPORTER
// is set (compose.yaml sets it; nested compose defaults do not parse).
func defaultHostSpecs(get func(string) string) (hosts, containerExporters string) {
	hosts = get("HOSTS")
	containerExporters = get("CONTAINER_EXPORTERS")
	name := get("LOCAL_HOST_NAME")
	if name == "" {
		return hosts, containerExporters
	}
	if hosts == "" {
		hosts = name + "=http://host.containers.internal:9100"
	}
	if containerExporters == "" && get("LOCAL_CONTAINER_EXPORTER") != "" {
		containerExporters = name + "=http://host.containers.internal:9882"
	}
	return hosts, containerExporters
}

// collectorSpecs returns the COLLECTORS value. Unset takes the compose default; set to "" means no gnmic collectors
// (k8s: the gnmic pods have random names, so there is no fixed list).
func collectorSpecs(lookup func(key string) (string, bool)) string {
	return otelURL(lookup, "COLLECTORS", "gnmic-1=http://gnmic-1:8800,gnmic-2=http://gnmic-2:8800")
}

// otelURLs returns the collector health and metrics URLs. A variable that is not set takes its compose
// default; a variable set to the empty string turns that check off. Both empty disables the collector check.
func otelURLs(lookup func(key string) (string, bool)) (health, metrics string) {
	return otelURL(lookup, "OTEL_HEALTH_URL", "http://otel-collector:13133/"),
		otelURL(lookup, "OTEL_METRICS_URL", "http://otel-collector:8888/metrics")
}

func otelURL(lookup func(key string) (string, bool), key, def string) string {
	if v, ok := lookup(key); ok {
		return v
	}
	return def
}

// statusHandler returns an HTTP handler that serves the current snapshot as JSON.
func statusHandler(st *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(st.Snapshot(time.Now())); err != nil {
			log.Printf("error encoding snapshot: %v", err)
		}
	}
}

func main() {
	// Read environment variables
	listen := env("LISTEN", ":8080")
	listenTLS := env("LISTEN_TLS", ":8443") // manager mode serves HTTPS only, on this address
	collectorsStr := collectorSpecs(os.LookupEnv)
	collectorsK8sSelector := env("COLLECTORS_K8S_SELECTOR", "")
	managerMode := env("MANAGER", "")
	natsURL := env("NATS_URL", "nats://nats:4222")
	natsSubject := env("NATS_SUBJECT", "mdt")
	natsMonURL := env("NATS_MON_URL", "http://nats:8222")
	consulURL := env("CONSUL_URL", "http://consul:8500")
	clusterName := env("CLUSTER_NAME", "mdt")
	outputURL := env("OUTPUT_URL", "http://gnmic-output:9273/metrics")
	mdtConfig := env("MDT_CONFIG", "/app/config/mdt.yaml")
	pollIntervalStr := env("POLL_INTERVAL", "15s")
	hostsStr, containerExportersStr := defaultHostSpecs(os.Getenv)
	hostNICIncludeStr := env("HOST_NIC_INCLUDE", "^(en|eth|em|bond|ib)[a-z0-9]*$")
	containerIncludeStr := env("CONTAINER_INCLUDE", "")

	// Parse collectors
	var cols []Collector
	if collectorsStr != "" {
		var err error
		cols, err = ParseCollectors(collectorsStr)
		if err != nil {
			log.Fatalf("parse collectors: %v", err)
		}
	}

	// Collectors are read on every poll: the gnmic pods with COLLECTORS_K8S_SELECTOR, else the COLLECTORS list.
	collectors := staticCollectors(cols)
	var kc *kube.Client
	if collectorsK8sSelector != "" || managerMode == "k8s" {
		client, err := kube.InCluster()
		if err != nil {
			log.Fatalf("kubernetes API: %v", err)
		}
		kc = client
	}
	if collectorsK8sSelector != "" {
		collectors = podCollectors(kc, collectorsK8sSelector)
	}

	// The manager (MANAGER=k8s): settings, rendered configs and history in ConfigMaps. MANAGER=podman keeps the same
	// objects as files in STATE_DIR (see package podman).
	var mgr *apply.Manager
	switch managerMode {
	case "":
	case "k8s", "podman":
		cat, err := catalog.Load()
		if err != nil {
			log.Fatalf("catalog: %v", err)
		}
		var cluster apply.Cluster = kc
		if managerMode == "podman" {
			pb, err := podman.New(env("STATE_DIR", "/app/state"))
			if err != nil {
				log.Fatalf("state dir: %v", err)
			}
			cluster = pb
		}
		mgr = apply.New(cluster, cat)
	default:
		log.Fatalf("MANAGER %q: only k8s and podman are known", managerMode)
	}

	// Parse poll interval
	poll, err := time.ParseDuration(pollIntervalStr)
	if err != nil {
		log.Fatalf("parse poll interval: %v", err)
	}

	// Parse hosts
	hosts, err := ParseHosts(hostsStr)
	if err != nil {
		log.Fatalf("parse hosts: %v", err)
	}

	// Parse thresholds
	th, err := ParseThresholds(os.Getenv)
	if err != nil {
		log.Fatalf("parse thresholds: %v", err)
	}

	// Parse OpenTelemetry collector thresholds
	otelTh, err := ParseOtelThresholds(os.Getenv)
	if err != nil {
		log.Fatalf("parse otel thresholds: %v", err)
	}
	otelHealthURL, otelMetricsURL := otelURLs(os.LookupEnv)

	// Parse container exporters (host name = podman exporter URL)
	containerExporters, err := ParseHosts(containerExportersStr)
	if err != nil {
		log.Fatalf("parse CONTAINER_EXPORTERS: %v", err)
	}

	// Compile container include pattern (empty matches all containers)
	containerInclude, err := regexp.Compile(containerIncludeStr)
	if err != nil {
		log.Fatalf("compile CONTAINER_INCLUDE pattern: %v", err)
	}

	// Compile NIC include pattern
	hostNICInclude, err := regexp.Compile(hostNICIncludeStr)
	if err != nil {
		log.Fatalf("compile HOST_NIC_INCLUDE pattern: %v", err)
	}

	// Create store
	st := NewStore(time.Now())

	// Set up signal handling
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Start collectors in goroutines
	var syncer *consulsync.Syncer
	var importer *netbox.Importer
	if mgr != nil {
		go runManager(ctx, st, mgr, 60*time.Second)
		// Targets of the applied settings, with the NetBox import, are registered in consul every 60 s and after each apply.
		// A NetBox read error fails the sync instead of deregistering the NetBox targets.
		syncer = consulsync.New(env("CONSUL_ADDR", "http://consul:8500"), func(ctx context.Context) (settings.Settings, error) {
			s, err := mgr.Current(ctx)
			if err != nil {
				return s, err
			}
			r, err := mgr.NetBoxResult(ctx)
			if err != nil {
				return s, err
			}
			s, _ = netbox.Effective(s, r, mgr.Catalog())
			return s, nil
		}, func(ok bool, detail string) {
			st.SetComponent(Component{Name: "targets", OK: ok, Detail: detail})
		})
		go syncer.Run(ctx, 60*time.Second)
		importer = netbox.New(mgr.Catalog(), mgr.Current, mgr.NetBoxToken, mgr.NetBoxResult, mgr.SaveNetBoxResult,
			func(ok bool, detail string) {
				st.SetComponent(Component{Name: "netbox", OK: ok, Detail: detail})
			})
		go importer.Run(ctx)
	}
	go RunAPI(ctx, st, collectors, poll)
	go RunConfig(ctx, st, mdtConfig, 60*time.Second)
	go RunNATS(ctx, st, natsURL, natsSubject)
	go RunMetrics(ctx, st, collectors, poll)
	go RunInfra(ctx, st, InfraConfig{
		ConsulURL:  consulURL,
		NATSMonURL: natsMonURL,
		OutputURL:  outputURL,
		Collectors: collectors,
		LockPrefix: "gnmic/" + clusterName + "/targets/",
	}, poll)
	if otelHealthURL != "" || otelMetricsURL != "" {
		go RunOtel(ctx, st, OtelConfig{
			HealthURL:  otelHealthURL,
			MetricsURL: otelMetricsURL,
			Thresholds: otelTh,
		}, poll)
	}
	if len(hosts) > 0 {
		go RunHosts(ctx, st, hosts, th, hostNICInclude, poll)
	}
	if len(containerExporters) > 0 {
		go RunContainers(ctx, st, containerExporters, containerInclude, poll)
	}

	// Set up HTTP routes
	mux := http.NewServeMux()
	mux.Handle("GET /", uiHandler())
	mux.HandleFunc("GET /api/status", statusHandler(st))
	mux.HandleFunc("GET /api/metrics", metricsHandler(outputURL))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	if mgr != nil {
		kick := func() { syncer.Kick(); importer.Kick() } // after an apply or rollback
		registerManagerAPI(mux, mgr, kick, importer)
	}

	// Start HTTP server
	server := &http.Server{
		Addr:    listen,
		Handler: mux,
	}
	serve := server.ListenAndServe
	if mgr != nil {
		// The certificate is read once here: a replaced mdt-tls Secret takes effect after a restart.
		ns := "" // podman: no namespace
		if kc != nil {
			ns = kc.Namespace()
		}
		cert, err := mgr.EnsureTLS(ctx, ns)
		if err != nil {
			log.Fatalf("manager certificate: %v", err)
		}
		server.Addr = listenTLS
		server.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		serve = func() error { return server.ListenAndServeTLS("", "") }
	}

	// Log startup
	log.Printf("listening on %s", server.Addr)

	// Start server in a goroutine
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- serve()
	}()

	// Wait for shutdown signal or server error
	select {
	case <-ctx.Done():
		// Graceful shutdown
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("server shutdown error: %v", err)
		}
	case err := <-serverErr:
		if err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}
}
