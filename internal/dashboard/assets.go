package dashboard

import (
	"embed"
	"net/http"
	"strings"
	"time"
)

//go:embed index.html app.js styles.css favicon.svg assets/fonts/*.woff2
var assets embed.FS

func Handler() http.Handler {
	files := http.FileServer(http.FS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && !strings.Contains(r.URL.Path, ".") {
			index, err := assets.ReadFile("index.html")
			if err == nil {
				http.ServeContent(w, r, "index.html", time.Time{}, strings.NewReader(string(index)))
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}
