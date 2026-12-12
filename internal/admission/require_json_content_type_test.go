package admission

import (
	"net/http"
	"testing"
)

func TestRequireJSONContentType(t *testing.T) {
	accepted := &http.Request{Header: http.Header{}}
	accepted.Header.Set("Content-Type", "application/json")
	if !RequireJSONContentType(accepted) {
		t.Fatal("application/json must be accepted")
	}
	missing := &http.Request{Header: http.Header{}}
	if RequireJSONContentType(missing) {
		t.Fatal("a missing media type must be refused")
	}
}
