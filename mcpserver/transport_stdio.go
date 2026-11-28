package mcpserver

import (
	"context"
	"io"
	"log/slog"
	"os"

	"github.com/mark3labs/mcp-go/server"
)

func (s *Server) ServeStdio(ctx context.Context) error {
	return s.serveStdio(ctx, os.Stdin, os.Stdout)
}

// serveStdio serves one client on in and out. Listen returns nil only when
// in reaches EOF, which means the client ended the session, so its claims
// are released; a canceled ctx (server shutdown) leaves them to lapse.
func (s *Server) serveStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	stdio := server.NewStdioServer(s.mcp)
	stdio.SetErrorLogger(slog.NewLogLogger(slog.Default().Handler(), slog.LevelError))
	err := stdio.Listen(ctx, in, out)
	if err == nil {
		s.releaseEndedSession(stdioSessionID, nil)
	}
	return err
}
