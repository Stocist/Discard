package server

import (
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Stocist/discard/internal/auth"
	"github.com/Stocist/discard/internal/database"
)

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	name := r.PathValue("path")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if user == nil || !fs.ValidPath(name) || name == "." {
		http.NotFound(w, r)
		return
	}
	ok, err := database.CanReadUpload(r.Context(), s.db, user.ID, filepath.FromSlash(name))
	if err != nil {
		log.Printf("upload permission check: %v", err)
		http.Error(w, "cannot check file access", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	file, err := os.OpenInRoot(s.uploadDir, filepath.FromSlash(name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}
