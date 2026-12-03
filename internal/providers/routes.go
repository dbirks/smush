package providers

import (
	"github.com/dbirks/smush/internal/httpx"
	"net/http"
	"strconv"
)

func Routes(reg *Registry, s *Service) []httpx.Route {
	return []httpx.Route{
		{Method: "GET", Pattern: "/admin/providers", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			v, e := reg.List(r.Context())
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, map[string]any{"items": v})
		}},
		{Method: "POST", Pattern: "/admin/providers", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			var p Provider
			if e := httpx.DecodeJSON(r, &p); e != nil {
				return e
			}
			if e := reg.Upsert(r.Context(), p); e != nil {
				return e
			}
			v, e := reg.Get(r.Context(), p.Alias)
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}},
		{Method: "DELETE", Pattern: "/admin/providers/{alias}", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			if e := reg.Delete(r.Context(), r.PathValue("alias")); e != nil {
				return e
			}
			w.WriteHeader(204)
			return nil
		}},
		{Method: "POST", Pattern: "/admin/providers/{alias}/probe", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			v, e := s.Probe(r.Context(), r.PathValue("alias"))
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}},
		{Method: "POST", Pattern: "/providers/{alias}/chat", Auth: httpx.AuthAny, Scope: "dev", MaxBody: 256 << 10, Handler: func(w http.ResponseWriter, r *http.Request) error {
			if e := checkApp(r); e != nil {
				return e
			}
			var req ChatRequest
			if e := httpx.DecodeJSON(r, &req); e != nil {
				return e
			}
			v, e := s.Chat(r.Context(), r.PathValue("alias"), req)
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}},
		{Method: "POST", Pattern: "/providers/{alias}/transcribe", Auth: httpx.AuthAny, Scope: "dev", MaxBody: 11 << 20, Handler: func(w http.ResponseWriter, r *http.Request) error {
			if e := checkApp(r); e != nil {
				return e
			}
			if e := r.ParseMultipartForm(11 << 20); e != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid multipart body")
			}
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
			f, h, e := r.FormFile("file")
			if e != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "audio file required")
			}
			defer f.Close()
			n, _ := strconv.ParseInt(r.FormValue("bytes"), 10, 64)
			if n == 0 {
				n = h.Size
			}
			v, e := s.Transcribe(r.Context(), r.PathValue("alias"), TranscribeRequest{Audio: f, Filename: h.Filename, MediaType: h.Header.Get("Content-Type"), Bytes: n, Language: r.FormValue("language")})
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}}}
}
func checkApp(r *http.Request) error {
	app := r.URL.Query().Get("app")
	if app == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "app is required")
	}
	if !httpx.ActorFrom(r.Context()).AllowsApp(app) {
		return httpx.Errorf(httpx.CodeForbidden, "app access denied")
	}
	return nil
}
