package traffic

import (
	"time"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

const paceWaitMax = 30 * time.Second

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
