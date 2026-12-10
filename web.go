package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed web/index.html
var pageHTML []byte

// imgPath maps a /img/<name> request to a PNG directly inside outDir; anything else is rejected.
func imgPath(outDir, name string) (string, bool) {
	out, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		return "", false
	}
	p, err := filepath.EvalSymlinks(filepath.Join(out, name))
	if err != nil || filepath.Dir(p) != out || filepath.Ext(p) != ".png" {
		return "", false
	}
	return p, true
}

// webHandler is the prompt page (:8189). It uses no ServeMux so ".." is not cleaned
// before imgPath sees it.
type webHandler struct {
	outDir string
	steps  int
}

func (wh webHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == "POST":
		wh.gen(w, r)
	case strings.HasPrefix(r.URL.Path, "/img/"):
		if p, ok := imgPath(wh.outDir, r.URL.Path[len("/img/"):]); ok {
			w.Header().Set("Content-Type", "image/png")
			http.ServeFile(w, r, p)
			return
		}
		reply(w, 404, "{}", "application/json")
	default:
		reply(w, 200, string(pageHTML), "text/html; charset=utf-8")
	}
}

func (wh webHandler) gen(w http.ResponseWriter, r *http.Request) {
	prompt := r.FormValue("prompt")
	if prompt == "" {
		jsonError(w, 400, "empty prompt")
		return
	}
	size := 768
	if r.FormValue("size") == "1024" {
		size = 1024
	}
	seed := int64(-1)
	if n, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("seed")), 10, 64); err == nil && n >= 0 {
		seed = n
	}
	path, secs, seed, err := generate(wh.outDir, prompt, size, size, wh.steps, seed)
	switch {
	case errors.Is(err, errComfyDown):
		jsonError(w, 503, "ComfyUI isn't running: start lai image")
	case err != nil:
		jsonError(w, 500, html.EscapeString(err.Error()))
	default:
		b, _ := json.Marshal(map[string]any{"file": filepath.Base(path), "seconds": secs, "seed": seed})
		reply(w, 200, string(b), "application/json")
	}
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	b, _ := json.Marshal(map[string]string{"error": msg})
	reply(w, code, string(b), "application/json")
}

func reply(w http.ResponseWriter, code int, body, ctype string) {
	w.Header().Set("Content-Type", ctype)
	w.WriteHeader(code)
	w.Write([]byte(body))
}
