// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/devstub"
	"github.com/VERA-Toolkit/VERA-Router/internal/sqlitestore"
)

func TestRunIsDisabledWithoutExplicitOptIn(t *testing.T) {
	if code := run(nil); code != 2 {
		t.Fatalf("run with no flags = %d; want 2 (disabled by default)", code)
	}
	if code := run([]string{"--addr", "127.0.0.1:8080"}); code != 2 {
		t.Fatalf("run without --dev-unauthenticated = %d; want 2", code)
	}
}

func TestRunRefusesNonLoopbackAddress(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8080", "10.1.2.3:8080", "localhost:8080", "::"} {
		t.Run(addr, func(t *testing.T) {
			if code := run([]string{"--dev-unauthenticated", "--addr", addr}); code != 2 {
				t.Fatalf("run on %q = %d; want 2 (refused before any database access)", addr, code)
			}
		})
	}
}

func TestOpenStoreWithoutDSNUsesBootstrapStore(t *testing.T) {
	t.Setenv(dsnEnv, "")
	path := filepath.Join(t.TempDir(), "router.db")
	t.Setenv(sqlitePathEnv, path)

	st, closeStore, err := openStore(context.Background())
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	defer closeStore()
	if got := st.(*sqlitestore.Store).Path(); got != path {
		t.Fatalf("store path = %q; want %q", got, path)
	}
	if err := st.(*sqlitestore.Store).Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestRequireLoopback(t *testing.T) {
	ok := []string{"127.0.0.1:8080", "127.0.0.5:1", "[::1]:8080"}
	for _, addr := range ok {
		if err := requireLoopback(addr); err != nil {
			t.Errorf("requireLoopback(%q) = %v; want nil", addr, err)
		}
	}
	bad := []string{"0.0.0.0:8080", "[::]:8080", "192.168.1.10:8080", "localhost:8080", "example.com:80", "127.0.0.1", ""}
	for _, addr := range bad {
		if err := requireLoopback(addr); err == nil {
			t.Errorf("requireLoopback(%q) = nil; want a loopback refusal", addr)
		}
	}
}

func TestDevHeadersMarkEveryResponse(t *testing.T) {
	h := withDevHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/anything", nil))
	if got := rec.Header().Get(devSafetyHeader); got != devSafetyValue {
		t.Fatalf("%s = %q; want %q", devSafetyHeader, got, devSafetyValue)
	}
}

func TestSyntheticChatRouteIsLabelled(t *testing.T) {
	const body = `{"model":"test-model","messages":[{"role":"user","content":"hello"}],"thinking":{"type":"disabled"}}`

	mux := http.NewServeMux()
	mux.HandleFunc("POST "+syntheticPath, handleSyntheticChat)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, syntheticPath, strings.NewReader(body)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(syntheticHeader); got != syntheticValue {
		t.Fatalf("%s = %q; want %q", syntheticHeader, got, syntheticValue)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q; want application/json", ct)
	}

	var payload struct {
		ID     string `json:"id"`
		Model  string `json:"model"`
		Usage  *struct{}
		Object string `json:"object"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode stub body: %v", err)
	}
	if payload.Model != devstub.StubModel {
		t.Fatalf("model = %q; want the stub marker %q", payload.Model, devstub.StubModel)
	}
	if payload.ID != devstub.StubID {
		t.Fatalf("id = %q; want the stub marker %q", payload.ID, devstub.StubID)
	}
	if payload.Usage != nil {
		t.Fatal("usage is present; a stub has no provider token counts")
	}
}

func TestSyntheticChatRouteRejectsInvalidRequest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+syntheticPath, handleSyntheticChat)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, syntheticPath, strings.NewReader(`{}`)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d; want 422", rec.Code)
	}
}
