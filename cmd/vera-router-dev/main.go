// SPDX-License-Identifier: Apache-2.0

// Command vera-router-dev is the development-only managed-call entry point.
//
// It exists so the managed-call start/lookup wiring can be exercised against a
// local PostgreSQL. It is disabled by default: it refuses to run without
// --dev-unauthenticated, it refuses any non-loopback listen address, and it
// labels every response as development-only, unauthenticated and unisolated.
// It is not a product server and must not be deployed.
//
// Startup performs the readiness check only. Schema migration stays an
// explicit maintenance action (cmd/vera-router-maintain -migrate); this command
// never migrates, creates a database, or falls back to an in-memory store.
//
// The development identity verifier is injected here and nowhere else: the
// admission package's default construction remains fail-closed.
//
// The managed model chain (internal/modelchain) is wired here too: provider
// dispatch is reachable only through the managed /vera/managed/v1/ dispatch
// operation and only when the fixed local configuration is complete. There is
// no /chat/completions route. Without a complete configuration the entry point
// still admits and looks up calls; dispatch rejects before any provider send.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
	"github.com/VERA-Toolkit/VERA-Router/internal/devstub"
	"github.com/VERA-Toolkit/VERA-Router/internal/modelchain"
	"github.com/VERA-Toolkit/VERA-Router/internal/pgstore"
	"github.com/VERA-Toolkit/VERA-Router/internal/sqlitestore"
	"github.com/VERA-Toolkit/VERA-Router/mcp"
)

const (
	dsnEnv        = "VERA_ROUTER_PG_DSN"
	sqlitePathEnv = "VERA_ROUTER_SQLITE_PATH"

	// devPrincipal is the fixed identity every request resolves to in
	// development. It is not a credential and carries no scope.
	devPrincipal = "dev:local"

	// devSafetyHeader labels every response of this entry point.
	devSafetyHeader = "X-VERA-Dev-Safety"
	devSafetyValue  = "development-only, unauthenticated, unisolated"

	// syntheticPath and syntheticHeader label the synthetic Chat Completions
	// stub route, which never calls a provider.
	syntheticPath   = "/dev/synthetic/chat"
	syntheticHeader = "X-VERA-Synthetic"
	syntheticValue  = "stub"

	maxDevBodyBytes = 1 << 20 // 1 MiB
)

// parseMCPMode validates the --mcp flag value; the default is off.
func parseMCPMode(mode string) (bool, error) {
	switch mode {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("--mcp must be \"off\" or \"on\" (got %q)", mode)
	}
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("vera-router-dev", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	addr := fs.String("addr", "127.0.0.1:8080", "loopback listen address")
	devUnauthenticated := fs.Bool("dev-unauthenticated", false,
		"serve the unauthenticated development entry point (required; the server is disabled without it)")
	mcpMode := fs.String("mcp", "off", "MCP gateway mode: off|on (default off)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	mcpEnabled, err := parseMCPMode(*mcpMode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "refusing to serve: %v\n", err)
		return 2
	}
	if mcpEnabled {
		module, err := mcp.New(mcp.Config{Enabled: true})
		if err != nil {
			fmt.Fprintf(os.Stderr, "refusing to serve: mcp module: %v\n", err)
			return 2
		}
		defer func() { _ = module.Close() }()
		fmt.Fprintln(os.Stderr, "MCP gateway: enabled (no targets configured on this entry point)")
	}
	if !*devUnauthenticated {
		fmt.Fprintln(os.Stderr, "refusing to serve: this development entry point is disabled by default; pass --dev-unauthenticated")
		return 2
	}
	if err := requireLoopback(*addr); err != nil {
		fmt.Fprintf(os.Stderr, "refusing to serve: %v\n", err)
		return 2
	}

	// Store selection: an explicit PostgreSQL DSN is the authoritative path.
	// Without one, the server falls back to the single-user SQLite bootstrap
	// store so that one device can run with zero external services. The SQLite
	// path is never an acceptance anchor.
	admissionStore, closeStore, err := openStore(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "store: %v\n", err)
		return 1
	}
	defer closeStore()

	admissionSvc := admission.NewService(admissionStore)
	chainSvc := newModelChainService(admissionStore)
	mux := buildMux(admissionSvc, chainSvc)
	if cfg, err := modelchain.LoadConfig(os.Getenv); err != nil {
		log.Printf("model chain: provider dispatch unavailable (%v)", err)
	} else {
		log.Printf("model chain: fixed local model %q; provider dispatch on %s", cfg.Model, modelchain.DispatchPath)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           withDevHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("vera-router-dev serving on %s: development-only, unauthenticated, unisolated; schema checked, not migrated", *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		return 1
	}
	return 0
}

// buildMux assembles the development entry point. The admission subtree serves
// start/lookup; the model-chain operations are registered as more specific
// patterns on the same managed surface. No generic Chat Completions route is
// added.
func buildMux(admissionSvc *admission.Service, chainSvc *modelchain.Service) *http.ServeMux {
	mux := http.NewServeMux()
	// The verifier is injected explicitly here: every request is authenticated
	// as the fixed development principal. No other entry point does this, and
	// the admission package default still rejects every request.
	mux.Handle("/vera/managed/v1/", admission.NewHandler(admissionSvc, devIdentity))
	modelchain.Register(mux, chainSvc, devIdentity)
	mux.HandleFunc("POST "+syntheticPath, handleSyntheticChat)
	return mux
}

// newModelChainService wires the fixed local configuration from the process
// environment and the one production provider sender. Configuration is read per
// dispatch, so a missing credential, model or price rejects the affected action
// without stopping the admission service.
func newModelChainService(store admission.Store) *modelchain.Service {
	return modelchain.NewService(store, func() (modelchain.Config, error) {
		return modelchain.LoadConfig(os.Getenv)
	}, func(cfg modelchain.Config) modelchain.Sender {
		return modelchain.NewHTTPSender(cfg)
	})
}

// devIdentity is the development-only identity verifier. It authenticates every
// request as the fixed development principal and never inspects the request, so
// it proves nothing about real authentication.
func devIdentity(context.Context, *http.Request) (admission.Identity, error) {
	return admission.Identity{Principal: devPrincipal}, nil
}

// withDevHeaders marks every response of this entry point.
func withDevHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(devSafetyHeader, devSafetyValue)
		next.ServeHTTP(w, r)
	})
}

// handleSyntheticChat returns a deterministic synthetic Chat Completions
// response for a Chat Completions request. It contacts no provider and proves
// nothing about provider availability; it only exercises the internal/deepseek
// codec and its wiring.
func handleSyntheticChat(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDevBodyBytes))
	if err != nil {
		http.Error(w, "request body could not be read", http.StatusBadRequest)
		return
	}
	var req deepseek.Request
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid chat request: "+err.Error(), http.StatusBadRequest)
		return
	}
	resp, err := devstub.Chat(&req)
	if err != nil {
		http.Error(w, "invalid chat request: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, "encode synthetic response failed", http.StatusInternalServerError)
		return
	}
	// Decode the payload before serving it, so a codec break surfaces here
	// instead of in a consumer that cannot read the stub.
	if _, err := deepseek.DecodeResponse(payload); err != nil {
		http.Error(w, "synthetic response failed codec round-trip: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(syntheticHeader, syntheticValue)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

// openStore selects the admission store. With VERA_ROUTER_PG_DSN set, the
// PostgreSQL backend is connected and readiness-checked exactly as before (the
// development server never migrates). With it unset, the single-user SQLite
// bootstrap store is opened, creating the file and schema on first use.
func openStore(ctx context.Context) (admission.Store, func(), error) {
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		path := os.Getenv(sqlitePathEnv)
		if path == "" {
			path = sqlitestore.DefaultFileName
		}
		st, err := sqlitestore.Open(path)
		if err != nil {
			return nil, nil, err
		}
		log.Printf("%s (file: %s)", sqlitestore.StatusLine, st.Path())
		return st, func() { _ = st.Close() }, nil
	}

	pool, err := pgstore.NewPool(dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid config: %w", err)
	}
	if err := pool.Connect(ctx); err != nil {
		pool.Close()
		return nil, nil, fmt.Errorf("connect: %w", err)
	}
	// Check only. The development server never migrates.
	if err := pool.Check(ctx); err != nil {
		pool.Close()
		return nil, nil, fmt.Errorf("not ready: %w", err)
	}
	return pgstore.NewAdmissionStore(pool), pool.Close, nil
}

// requireLoopback accepts only a loopback IP listen address. A hostname is
// rejected even when it resolves to loopback, so the binding cannot change with
// name resolution.
func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("address %q: %w", addr, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("address %q is not a loopback IP; this entry point serves 127.0.0.1 only", addr)
	}
	return nil
}
