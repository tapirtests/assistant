package api

import (
	"embed"
	"mime"
	"net/http"
	"path"
)

//go:embed docs/index.html docs/initialize.js docs/vendor
var swaggerUI embed.FS

func registerDocs(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs/{$}", serveDocsFile("docs/index.html"))
	mux.HandleFunc("GET /docs/initialize.js", serveDocsFile("docs/initialize.js"))
	for _, name := range []string{"swagger-ui-bundle.js", "swagger-ui.css", "LICENSE", "NOTICE", "swagger-ui-bundle.js.LICENSE.txt"} {
		mux.HandleFunc("GET /docs/"+name, serveDocsFile("docs/vendor/"+name))
	}
}

func serveDocsFile(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mediaType := mime.TypeByExtension(path.Ext(name))
		if mediaType == "" {
			mediaType = "text/plain; charset=utf-8"
		}
		w.Header().Set("Content-Type", mediaType)
		// Swagger UI uses inline styles and images encoded as data URLs.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		http.ServeFileFS(w, r, swaggerUI, name)
	}
}
