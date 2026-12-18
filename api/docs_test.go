package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serveDocs(method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	if !DocsHandler(rec, httptest.NewRequest(method, path, nil)) {
		rec.Code = -1
	}
	return rec
}

func TestDocsServeSpecAndPage(t *testing.T) {
	yamlRec := serveDocs(http.MethodGet, "/api/openapi.yaml")
	if yamlRec.Code != 200 || !strings.HasPrefix(yamlRec.Body.String(), "openapi:") {
		t.Fatalf("yaml: %d", yamlRec.Code)
	}
	jsonRec := serveDocs(http.MethodGet, "/api/openapi.json")
	var doc struct {
		Paths map[string]any `json:"paths"`
		Info  struct{ Title string }
	}
	if jsonRec.Code != 200 || json.Unmarshal(jsonRec.Body.Bytes(), &doc) != nil || len(doc.Paths) < 50 || doc.Info.Title != "Payesh API" {
		t.Fatalf("json: %d paths=%d", jsonRec.Code, len(doc.Paths))
	}
	for _, p := range []string{"/api/docs", "/api/docs/docs.js", "/api/docs/docs.css"} {
		rec := serveDocs(http.MethodGet, p)
		if rec.Code != 200 || rec.Body.Len() == 0 || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
}

func TestDocsRejectsOtherMethodsAndPaths(t *testing.T) {
	if rec := serveDocs(http.MethodPost, "/api/docs"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", rec.Code)
	}
	if rec := serveDocs(http.MethodGet, "/api/v1/servers"); rec.Code != -1 {
		t.Fatal("handled an unrelated path")
	}
}
