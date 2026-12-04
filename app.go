package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const pagePath = "/iqtest/"
const historyPageSize = 12

type application struct {
	runner *scheduler
}

func (a *application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "检测页仅提供记录查询。"})
		return
	}

	switch r.URL.Path {
	case "/", "/iqtest":
		http.Redirect(w, r, pagePath, http.StatusSeeOther)
	case pagePath:
		// Sub2API's URL menu adds launch parameters. The dashboard never uses them.
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Redirect(w, r, pagePath, http.StatusSeeOther)
			return
		}
		serveAsset(w, r, "index.html", "text/html; charset=utf-8")
	case pagePath + "app.js":
		serveAsset(w, r, "app.js", "text/javascript; charset=utf-8")
	case pagePath + "style.css":
		serveAsset(w, r, "style.css", "text/css; charset=utf-8")
	case pagePath + "api/history":
		page := 1
		if requested := r.URL.Query().Get("page"); requested != "" {
			value, err := strconv.Atoi(requested)
			if err != nil || value < 1 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "页码应为正整数。"})
				return
			}
			page = value
		}
		var groupID int64
		if selected := r.URL.Query().Get("group"); selected != "" {
			id, err := strconv.ParseInt(selected, 10, 64)
			if err != nil || id <= 0 || strconv.FormatInt(id, 10) != selected {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "分组 ID 应为正整数。"})
				return
			}
			groupID = id
		}
		writeJSON(w, http.StatusOK, a.runner.snapshotForGroup(page, groupID))
	default:
		http.NotFound(w, r)
	}
}

func serveAsset(w http.ResponseWriter, r *http.Request, file, mediaType string) {
	data, err := webFiles.ReadFile("web/" + file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func validAPIKey(key string) bool {
	if len(key) == 0 || len(key) > 512 || strings.ContainsRune(key, ',') {
		return false
	}
	for _, letter := range key {
		if letter < 33 || letter > 126 {
			return false
		}
	}
	return true
}
