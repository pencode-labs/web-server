package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pencode-labs/pencode/peb"
)

const (
	serverActionID = "web-server"
	runningColor   = "#25864C"
)

var idleAction = peb.Action{
	ID:       serverActionID,
	Text:     "Web Server",
	Tooltip:  "Start Web Server",
	Icon:     "resources/globe.svg",
	Location: peb.StatusBar,
}

type serverSession struct {
	ctx         context.Context
	publisher   *peb.ActionPublisher
	openBrowser func(string) error
	stop        context.CancelFunc
	available   []netip.Addr
	selected    []netip.Addr
	mu          sync.Mutex
}

func main() {
	if err := serveExtension(os.Stdin, os.Stdout, openBrowser); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serveExtension(input io.Reader, output io.Writer, open func(string) error) error {
	var session *serverSession
	return peb.ServeExtension(input, output, peb.Contributions{Actions: []peb.Action{idleAction, bindingsAction}}, peb.Handlers{
		ActivateActions: func(ctx context.Context, publisher *peb.ActionPublisher) {
			session = &serverSession{ctx: ctx, publisher: publisher, openBrowser: open}
		},
		Action: func(action peb.ActionContext) error {
			return session.action(action)
		},
		UIEvent: func(event peb.UIEvent) error { return session.menuEvent(event) },
	})
}

func (s *serverSession) action(action peb.ActionContext) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !filepath.IsAbs(action.ProjectPath) {
		return errors.New("open a project to use Web Server")
	}
	if action.ID == bindingsAction.ID {
		return s.showBindings(action)
	}
	if s.stop != nil {
		s.stop()
		return nil
	}
	if len(s.selected) == 0 {
		return s.showBindings(action)
	}
	return s.start(action.ProjectPath)
}

// start holds mu and captures the selection for this run.
func (s *serverSession) start(project string) error {
	pending := idleAction
	pending.Text, pending.Tooltip, pending.Disabled = "Listening..", "Starting Web Server", true
	if err := s.publisher.Update(pending); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.stop = cancel
	addresses := slices.Clone(s.selected)
	slices.SortFunc(addresses, netip.Addr.Compare)
	go func() {
		if err := s.serve(ctx, project, addresses); err != nil && ctx.Err() == nil {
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

func (s *serverSession) serve(ctx context.Context, project string, addresses []netip.Addr) error {
	// Let the workbench render the pending action even when binding is immediate.
	pending := time.NewTimer(180 * time.Millisecond)
	defer pending.Stop()
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer root.Close()
	listeners := make([]net.Listener, 0, len(addresses))
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	var config net.ListenConfig
	port := uint16(0)
	urls := make([]string, 0, len(addresses))
	for _, ip := range addresses {
		network := "tcp6"
		if ip.Is4() {
			network = "tcp4"
		}
		listener, err := config.Listen(ctx, network, netip.AddrPortFrom(ip, port).String())
		if err != nil {
			return err
		}
		listeners = append(listeners, listener)
		port = uint16(listener.Addr().(*net.TCPAddr).Port)
		host := netip.AddrPortFrom(ip, port).String()
		urls = append(urls, "http://"+strings.Replace(host, "%", "%25", 1))
	}

	files := http.FileServerFS(root.FS())
	server := http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !allowedHost(r.Host, addresses) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			files.ServeHTTP(w, r)
		}),
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-pending.C:
	}
	running := idleAction
	running.Text = ":" + strconv.Itoa(int(port))
	running.Tooltip = "Stop Web Server (" + strings.Join(urls, ", ") + ")"
	running.Color, running.IconColor = runningColor, runningColor
	if err := s.publisher.Update(running); err != nil {
		return err
	}
	go func() {
		if ctx.Err() == nil {
			if err := s.openBrowser(urls[0]); err != nil {
				fmt.Fprintln(os.Stderr, "Web Server: could not open browser:", err)
			}
		}
	}()
	results := make(chan error, len(listeners))
	for _, listener := range listeners {
		go func() { results <- server.Serve(listener) }()
	}
	err = <-results
	_ = server.Close()
	for range len(listeners) - 1 {
		<-results
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func allowedHost(authority string, addresses []netip.Addr) bool {
	host, _, err := net.SplitHostPort(authority)
	if err != nil {
		host = authority
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
	}
	if strings.EqualFold(host, "localhost") {
		return slices.ContainsFunc(addresses, netip.Addr.IsLoopback)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap().WithZone("")
	return slices.ContainsFunc(addresses, func(bound netip.Addr) bool { return bound.WithZone("") == ip })
}

func openBrowser(address string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", address).Run()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", address).Run()
	default:
		return exec.Command("xdg-open", address).Run()
	}
}
