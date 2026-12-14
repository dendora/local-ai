package main

import (
	_ "embed"
	"net/http"
)

// pageHTML is the prompt page served at GET /: a form that posts to /lai/image and shows the PNG.
//
//go:embed web/index.html
var pageHTML []byte

func (s *Server) handlePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(pageHTML)
}
