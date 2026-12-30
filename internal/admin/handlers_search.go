package admin

import (
	"errors"
	"net/http"

	"github.com/moying/agenthub/internal/websearch"
)

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	svc := s.opts.Search
	if r.Method == http.MethodGet {
		writeJSON(w, 200, svc.Status())
		return
	}
	if r.Header.Get("X-Requested-With") != "agenthub" {
		writeError(w, 403, "缺少 CSRF 头")
		return
	}
	var req struct {
		Query   string `json:"query"`
		Summary bool   `json:"summary"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if decode(r, &req) != nil {
		writeError(w, 400, "请检查关键词")
		return
	}
	result, err := svc.Search(r.Context(), req.Query, req.Summary)
	if err != nil {
		code := http.StatusBadGateway
		switch {
		case errors.Is(err, websearch.ErrQuery), errors.Is(err, websearch.ErrSensitive):
			code = 400
		case errors.Is(err, websearch.ErrOff):
			code = 503
		case errors.Is(err, websearch.ErrBusy), errors.Is(err, websearch.ErrQuota):
			code = 429
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, 200, result)
}
