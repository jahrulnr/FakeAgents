package httpapi

import (
	"net/http"

	"github.com/jahrulnr/fakeagents/internal/dialect"
	"github.com/jahrulnr/fakeagents/internal/httpx"
)

// mountDialects registers every provider dialect under /dialects/{name}.
func (s *Server) mountDialects(mux *http.ServeMux) {
	for _, provider := range dialect.All() {
		for i := range provider.Routes {
			route := &provider.Routes[i]
			mux.HandleFunc(route.Method+" "+provider.Mount(route.Path), s.openai.DialectRoute(provider, route))
		}
		mux.HandleFunc("GET "+provider.Mount(dialect.AssetPath)+"{file}", s.openai.DialectAsset)
	}
}

func (s *Server) dialectsHandler(w http.ResponseWriter, r *http.Request) {
	if !s.debugEnabled(w, r) {
		return
	}
	type entry struct {
		Name       string   `json:"name"`
		Title      string   `json:"title"`
		Path       string   `json:"path"`
		Hosts      []string `json:"hosts"`
		Routes     []string `json:"routes"`
		Sources    []string `json:"sources"`
		Unverified []string `json:"unverified"`
	}
	data := make([]entry, 0, len(dialect.All()))
	for _, provider := range dialect.All() {
		item := entry{
			Name: provider.Name, Title: provider.Title, Path: provider.Mount(""), Hosts: provider.Hosts,
			Sources: provider.Sources, Unverified: append([]string{}, provider.Unverified...),
		}
		for _, route := range provider.Routes {
			item.Routes = append(item.Routes, route.Method+" "+route.Path)
		}
		data = append(data, item)
	}
	_ = httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}
