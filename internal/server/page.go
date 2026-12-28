package server

// GET / shows a signed-in person how things stand. It shares the address with
// /mcp but not the sign-in: PageAccess accepts only one made for the page.

import (
	"net/http"
	"strings"
)

const (
	pagePath = "/"
	// Its own rate, so that loading the page takes nothing from /mcp.
	pagesPerMinute = 30
)

// servePage runs every refusal in order before the page hears of the request.
func (f *front) servePage(rec *recorder, req *http.Request) {
	switch {
	case req.URL.EscapedPath() != pagePath || req.URL.RawQuery != "" || req.URL.ForceQuery:
		rec.refuse(http.StatusNotFound, "path")
		return
	case strings.ToLower(req.Host) != f.host:
		rec.refuse(http.StatusMisdirectedRequest, "host")
		return
	}
	if !f.fromProxy(rec, req) {
		return
	}
	switch {
	case req.Method != http.MethodGet:
		rec.Header().Set("Allow", http.MethodGet)
		rec.refuse(http.StatusMethodNotAllowed, "method")
		return
	// An unknown length, -1, is a body too.
	case req.ContentLength != 0:
		rec.refuse(http.StatusBadRequest, "page_body")
		return
	}
	if f.authenticate(rec, req, f.opts.PageAccess) && f.spend(rec, &f.pageRate) {
		f.opts.Page.ServeHTTP(rec, req)
	}
}
