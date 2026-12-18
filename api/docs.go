package api

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed docs/index.html docs/docs.js docs/docs.css
var docsFiles embed.FS

var (
	specJSONOnce sync.Once
	specJSON     []byte
)

// openAPIJSON converts the embedded YAML once so the docs page can read it
// without shipping a YAML parser to the browser.
func openAPIJSON() []byte {
	specJSONOnce.Do(func() {
		var doc any
		if err := yaml.Unmarshal(OpenAPI, &doc); err != nil {
			return
		}
		specJSON, _ = json.Marshal(doc)
	})
	return specJSON
}

// DocsHandler serves the OpenAPI description and a self-contained, rendered
// reference. It answers only /api/openapi.yaml, /api/openapi.json, /api/docs,
// and the docs page's own assets; it reports whether the request was handled.
// None of it carries secrets, so no sign-in is needed.
func DocsHandler(w http.ResponseWriter, r *http.Request) bool {
	var name, contentType string
	var body []byte
	switch r.URL.Path {
	case "/api/openapi.yaml":
		body, contentType = OpenAPI, "application/yaml; charset=utf-8"
	case "/api/openapi.json":
		body, contentType = openAPIJSON(), "application/json; charset=utf-8"
	case "/api/docs", "/api/docs/":
		name, contentType = "docs/index.html", "text/html; charset=utf-8"
	case "/api/docs/docs.js":
		name, contentType = "docs/docs.js", "text/javascript; charset=utf-8"
	case "/api/docs/docs.css":
		name, contentType = "docs/docs.css", "text/css; charset=utf-8"
	default:
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return true
	}
	if name != "" {
		data, err := docsFiles.ReadFile(name)
		if err != nil {
			return false
		}
		body = data
	}
	if len(body) == 0 {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return true
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	return true
}
