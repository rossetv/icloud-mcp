package apple

import (
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

// jar holds the kept cookies and no other.
type jar []login.Cookie

func same(a login.Cookie) func(login.Cookie) bool {
	return func(b login.Cookie) bool { return a.Name == b.Name && a.Domain == b.Domain && a.Path == b.Path }
}

func (j *jar) put(c login.Cookie) {
	if i := slices.IndexFunc(*j, same(c)); i >= 0 {
		(*j)[i] = c
		return
	}
	*j = append(*j, c)
}

// header is what a browser would send to that address.
func (j jar) header(u *url.URL, now time.Time) string {
	var cs []login.Cookie
	for _, c := range j {
		host := u.Hostname()
		if strings.HasPrefix(c.Domain, ".") {
			if host != c.Domain[1:] && !strings.HasSuffix(host, c.Domain) {
				continue
			}
		} else if host != c.Domain {
			continue
		}
		if c.Path != "/" && u.Path != c.Path && !strings.HasPrefix(u.Path, strings.TrimSuffix(c.Path, "/")+"/") {
			continue
		}
		if c.Expires > 0 && now.Unix() >= int64(c.Expires) {
			continue
		}
		cs = append(cs, c)
	}
	sort.Slice(cs, func(a, b int) bool {
		if len(cs[a].Path) != len(cs[b].Path) {
			return len(cs[a].Path) > len(cs[b].Path)
		}
		return cs[a].Name < cs[b].Name
	})
	var parts []string
	for _, c := range cs {
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

// merge takes Set-Cookie lines as a browser would.
func (j *jar) merge(lines []string, host string, now time.Time) {
	for _, l := range lines {
		p, err := http.ParseSetCookie(l)
		if err != nil {
			continue
		}
		// The raw value: Go's parser strips the quotes Apple's values carry.
		first, _, _ := strings.Cut(l, ";")
		_, raw, _ := strings.Cut(first, "=")
		c := login.Cookie{Name: p.Name, Value: strings.TrimSpace(raw), Domain: host, Path: "/", Expires: -1, HTTPOnly: p.HttpOnly}
		if p.Domain != "" {
			c.Domain = "." + strings.ToLower(strings.TrimPrefix(p.Domain, "."))
		}
		// "."+host is Domain=host, which a browser keeps.
		if !c.Kept() || (c.Domain != host && c.Domain != "."+host && !strings.HasSuffix(host, c.Domain)) {
			continue
		}
		if p.Path != "" {
			c.Path = p.Path
		}
		gone := p.MaxAge < 0
		if p.MaxAge > 0 {
			c.Expires = float64(now.Unix() + int64(p.MaxAge))
		} else if !p.Expires.IsZero() {
			c.Expires = float64(p.Expires.Unix())
			gone = gone || !p.Expires.After(now)
		}
		if gone {
			*j = slices.DeleteFunc(*j, same(c))
			continue
		}
		j.put(c)
	}
}
