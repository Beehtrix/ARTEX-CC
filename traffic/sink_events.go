package traffic

import (
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

func (s *sink) Requestheaders(f *mproxy.Flow) {
	if f.Request == nil {
		return
	}
	f.Request.Header.Del("Proxy-Authorization")
}

func (s *sink) ClientDisconnected(_ *mproxy.ClientConn) {
	if s.t != nil {
		s.t.snaps.requestSweep()
	}
}
