package web

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
)

// templatesFS embeds the HTML templates.
//
//go:embed templates/*.html
var templatesFS embed.FS

// templates parses the application templates.
var templates = template.Must(template.New("").ParseFS(templatesFS, "templates/*.html"))

type layoutData struct {
	Body      template.HTML // pre-rendered page body
	BodyClass string
}

// render executes the page template and wraps it into the layout.
func (s *Server) render(w http.ResponseWriter, r *http.Request, page, bodyClass string, data any) {
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, page, data); err != nil {
		s.log.ErrorContext(r.Context(), "[http] template error: "+err.Error(), "template", page)
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, "layout.html", layoutData{Body: template.HTML(body.String()), BodyClass: bodyClass}); err != nil {
		s.log.ErrorContext(r.Context(), "[http] template error: "+err.Error(), "template", "layout.html")
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(buf.Bytes()); err != nil {
		s.log.WarnContext(r.Context(), "[http] write error: "+err.Error())
	}
}
