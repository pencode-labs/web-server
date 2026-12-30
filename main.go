package main

import (
	"context"
	"encoding/json"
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
	portModeID     = "portMode"
	fixedPortID    = "fixedPort"
)

var serverSettings = []peb.Setting{
	{
		ID:          portModeID,
		Label:       "Port mode",
		Description: "Choose whether Web Server uses a random or fixed port.",
		Type:        peb.SettingString,
		Default:     json.RawMessage(`"random"`),
		Options: []peb.SettingOption{
			{Value: "random", Label: "Random"},
			{Value: "fixed", Label: "Fixed"},
		},
	},
	{
		ID:          fixedPortID,
		Label:       "Fixed port",
		Description: "Port used when Port mode is Fixed. Valid values are 1-65535.",
		Type:        peb.SettingInteger,
		Default:     json.RawMessage(`8080`),
	},
}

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
	portErr     error
	available   []netip.Addr
	selected    []netip.Addr
	mu          sync.Mutex
	port        uint16
}

func main() {
	if err := serveExtension(os.Stdin, os.Stdout, openBrowser); err != nil {
		fmt.Fprintln(os.Stderr, "[ERROR]", err)
		os.Exit(1)
	}
}

func serveExtension(input io.Reader, output io.Writer, open func(string) error) error {
	session := &serverSession{openBrowser: open}
	return peb.ServeExtension(input, output, peb.Contributions{Actions: []peb.Action{idleAction, bindingsAction}, Settings: serverSettings}, peb.Handlers{
		Settings: func(values peb.SettingValues) error {
			// Defer validation errors to Start so an invalid saved port can be corrected live.
			session.port, session.portErr = configuredPort(values)
			return nil
		},
		ActivateActions: func(ctx context.Context, publisher *peb.ActionPublisher) {
			session.ctx, session.publisher = ctx, publisher
		},
		Action:  session.action,
		UIEvent: session.menuEvent,
	})
}

func configuredPort(values peb.SettingValues) (uint16, error) {
	mode, err := peb.DecodeSetting[string](values, portModeID)
	if err != nil {
		return 0, err
	}
	if mode == "random" {
		return 0, nil
	}
	fixed, err := peb.DecodeSetting[int64](values, fixedPortID)
	if err != nil {
		return 0, err
	}
	if fixed < 1 || fixed > 65535 {
		return 0, errors.New("fixed port must be between 1 and 65535")
	}
	return uint16(fixed), nil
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
	return s.start(action.ProjectPath, false)
}

// start holds mu and captures the addresses and port for this run.
func (s *serverSession) start(project string, fromMenu bool) error {
	if s.portErr != nil {
		return s.portErr
	}
	if fromMenu {
		if err := s.publisher.CloseUI(bindingsMenuID); err != nil {
			return err
		}
	}
	pending := idleAction
	pending.Text, pending.Tooltip, pending.Disabled = "Listening..", "Starting Web Server", true
	if err := s.publisher.Update(pending); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.stop = cancel
	addresses := slices.Clone(s.selected)
	slices.SortFunc(addresses, netip.Addr.Compare)
	port := s.port
	go func() {
		if err := s.serve(ctx, project, addresses, port); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "[ERROR]", err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		cancel()
		s.stop = nil
		_ = s.publisher.Update(idleAction)
	}()
	return nil
}

func (s *serverSession) serve(ctx context.Context, project string, addresses []netip.Addr, port uint16) error {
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
		if port == 0 {
			port = uint16(listener.Addr().(*net.TCPAddr).Port)
		}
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
			if strings.HasSuffix(r.URL.Path, ".wasm.br") {
				w.Header().Set("Content-Type", "application/wasm")
				w.Header().Set("Content-Encoding", "br")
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
				fmt.Fprintln(os.Stderr, "[WARN] Could not open browser:", err)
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
