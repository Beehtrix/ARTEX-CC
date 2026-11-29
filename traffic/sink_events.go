package traffic

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/egress"
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

// paceWaitMax bounds how long one request waits for its host's pacing. Past it
// the request goes out unpaced, so a slow profile never hangs a command.
const paceWaitMax = 30 * time.Second

// Requestheaders runs before a request goes upstream. Every request through the
// proxy is traffic to a target, so each one is paced by the current noise
// profile: per request inside an intercepted tunnel and for plain HTTP, and once
// per connection for a tunnel passed through without interception, whose
// requests the proxy never sees.
func (s *sink) Requestheaders(f *mproxy.Flow) {
	if f.Request == nil {
		return
	}
	f.Request.Header.Del("Proxy-Authorization")
	if f.Request.URL == nil {
		return
	}
	if f.Request.Method == http.MethodConnect && (f.ConnContext == nil || f.ConnContext.Intercept) {
		return
	}
	pace(f)
}

func (s *sink) ClientDisconnected(_ *mproxy.ClientConn) {
	if s.t != nil {
		s.t.snaps.requestSweep()
	}
}

func pace(f *mproxy.Flow) {
	client := context.Background()
	if raw := f.Request.Raw(); raw != nil {
		client = raw.Context()
	}
	if client.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(client, paceWaitMax)
	defer cancel()
	host := paceKey(f.Request)
	if err := egress.Wait(ctx, host); err != nil && client.Err() == nil {
		if errors.Is(err, egress.ErrPaceBacklog) {
			slog.Warn("pacing backlog over the wait limit, sending unpaced", "host", host, "limit", paceWaitMax)
		} else {
			slog.Warn("pacing wait ended early, sending unpaced", "host", host, "err", err)
		}
	}
}

// paceKey is the pacing bucket of a request. A CONNECT target carries no scheme,
// so host:443 would get a bucket apart from the https requests to the same host
// once a tunnel is intercepted. Give it the scheme its port implies.
func paceKey(r *mproxy.Request) string {
	u := r.URL
	if r.Method == http.MethodConnect && u.Scheme == "" {
		c := *u
		c.Scheme = "https"
		if c.Port() == "80" {
			c.Scheme = "http"
		}
		u = &c
	}
	return egress.HostKey(u)
}
