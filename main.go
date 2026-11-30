package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pencode-labs/pencode/peb"
)

const runningColor = "#25864C"

var idleAction = peb.Action{
	ID:       "web-server",
	Text:     "Web Server",
	Tooltip:  "Start Web Server",
	Icon:     "resources/globe.svg",
	Location: peb.StatusBar,
}

type serverSession struct {
	ctx       context.Context
	publisher *peb.ActionPublisher
	stop      context.CancelFunc
	mu        sync.Mutex
}

func main() {
	if err := serveExtension(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serveExtension(input io.Reader, output io.Writer) error {
	var session *serverSession
	return peb.ServeExtension(input, output, peb.Contributions{Actions: []peb.Action{idleAction}}, peb.Handlers{
		ActivateActions: func(ctx context.Context, publisher *peb.ActionPublisher) {
			session = &serverSession{ctx: ctx, publisher: publisher}
		},
		Action: func(action peb.ActionContext) error {
			return session.toggle(action.ProjectPath)
		},
	})
}

func (s *serverSession) toggle(project string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		s.stop()
		return nil
	}
	if !filepath.IsAbs(project) {
		return errors.New("open a project to use Web Server")
	}

	pending := idleAction
	pending.Text, pending.Tooltip, pending.Disabled = "Listening..", "Starting Web Server", true
	if err := s.publisher.Update(pending); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.stop = cancel
	go func() {
		if err := s.serve(ctx, project); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "Web Server:", err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		cancel()
		s.stop = nil
		_ = s.publisher.Update(idleAction)
	}()
	return nil
}

func (s *serverSession) serve(ctx context.Context, project string) error {
	// Let the workbench render the pending action even when binding is immediate.
	pending := time.NewTimer(180 * time.Millisecond)
	defer pending.Stop()
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer root.Close()
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()

	files := http.FileServerFS(root.FS())
	server := http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := strings.Cut(r.Host, ":")
			if host != "127.0.0.1" && !strings.EqualFold(host, "localhost") {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			files.ServeHTTP(w, r)
		}),
	}
	defer server.Close()
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-pending.C:
	}
	running := idleAction
	running.Text = strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	running.Tooltip = "Stop Web Server (http://" + listener.Addr().String() + ")"
	running.Color, running.IconColor = runningColor, runningColor
	if err := s.publisher.Update(running); err != nil {
		return err
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
