package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pencode-labs/pencode/peb"
)

func TestStatusBarControlsProjectServer(t *testing.T) {
	project := t.TempDir()
	const index = "<h1>Project home</h1>"
	if err := os.WriteFile(filepath.Join(project, "index.html"), []byte(index), 0o600); err != nil {
		t.Fatal(err)
	}

	host, extension := net.Pipe()
	defer host.Close()
	done := make(chan error, 1)
	opened := make(chan string, 2)
	go func() {
		defer extension.Close()
		done <- serveExtension(extension, extension, func(address string) error {
			opened <- address
			return nil
		})
	}()
	if err := host.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader, writer := peb.Reader{Source: host}, peb.Writer{Target: host}
	write := func(kind peb.Kind, id uint32, data []byte) {
		t.Helper()
		if err := writer.Write(kind, id, data); err != nil {
			t.Fatal(err)
		}
	}
	read := func() peb.Frame {
		t.Helper()
		frame, err := reader.Read()
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	hello, err := peb.EncodeHello(nil, peb.Hello{Host: "test", Capabilities: peb.Capabilities})
	if err != nil {
		t.Fatal(err)
	}
	write(peb.Initialize, 1, hello)
	registration := read()
	if registration.Kind != peb.Register {
		t.Fatalf("expected registration, got %v", registration.Kind)
	}
	contributions, err := peb.DecodeContributions(registration.Payload)
	if err != nil || !contributions.ActionService || !slices.EqualFunc(contributions.Actions, []peb.Action{idleAction, bindingsAction}, peb.Action.Equal) {
		t.Fatalf("invalid registration: %+v (%v)", contributions, err)
	}
	configure := func(id uint32, saved peb.SettingValues) {
		t.Helper()
		data, err := peb.EncodeSettingValues(nil, peb.ResolveSettings(contributions.Settings, saved))
		if err != nil {
			t.Fatal(err)
		}
		write(peb.SettingsRequest, id, data)
		if frame := read(); frame.Kind != peb.SettingsResponse || frame.ID != id {
			t.Fatalf("missing settings acknowledgement: %+v", frame)
		}
	}
	configure(30, nil)
	write(peb.ActionActivate, 0, nil)
	click, err := peb.EncodeActionContext(nil, peb.ActionContext{ID: idleAction.ID, ProjectPath: project})
	if err != nil {
		t.Fatal(err)
	}
	menuAction := peb.ActionContext{ID: bindingsAction.ID, ProjectPath: project}
	menu, err := peb.EncodeActionContext(nil, menuAction)
	if err != nil {
		t.Fatal(err)
	}
	readMenu := func(id uint32) peb.UI {
		t.Helper()
		frame := read()
		if frame.Kind != peb.UIUpdate {
			t.Fatalf("expected bindings menu, got %v", frame.Kind)
		}
		ui, err := peb.DecodeUI(frame.Payload)
		if err != nil || ui.ID != bindingsMenuID || ui.Kind != peb.ContextMenu || ui.Anchor != idleAction.ID || ui.View == nil {
			t.Fatalf("invalid bindings menu: %+v (%v)", ui, err)
		}
		if frame := read(); frame.Kind != peb.ActionResponse || frame.ID != id {
			t.Fatalf("missing menu acknowledgement: %+v", frame)
		}
		return ui
	}
	write(peb.ActionInvoke, 10, click)
	if ui := readMenu(10); strings.Contains(ui.View.HTML, " checked") {
		t.Fatalf("first start preselected a binding: %s", ui.View.HTML)
	}
	write(peb.ActionInvoke, 11, menu)
	ui := readMenu(11)
	var addresses []netip.Addr
	for _, binding := range ui.View.Events {
		if binding.Kind != "change" {
			continue
		}
		ip, err := netip.ParseAddr(binding.Ref)
		if err != nil {
			t.Fatal(err)
		}
		if ip.IsLoopback() && (ip.String() == "127.0.0.1" || ip.String() == "::1") {
			addresses = append(addresses, ip)
		}
	}
	if len(addresses) == 0 {
		t.Fatal("menu did not offer a loopback IP address")
	}
	writeEvent := func(id uint32, kind, ref string, checked bool) {
		t.Helper()
		data, err := peb.EncodeUIEvent(nil, peb.UIEvent{ID: bindingsMenuID, Context: menuAction, Event: peb.EditorEvent{Kind: kind, Ref: ref, Checked: checked}})
		if err != nil {
			t.Fatal(err)
		}
		write(peb.UIRequest, id, data)
	}
	for i, ip := range addresses {
		id := uint32(12 + i)
		writeEvent(id, "change", ip.String(), true)
		if frame := read(); frame.Kind != peb.UIResponse || frame.ID != id {
			t.Fatalf("missing binding acknowledgement: %+v", frame)
		}
	}
	update := func(frame peb.Frame) peb.Action {
		t.Helper()
		if frame.Kind != peb.ActionUpdate {
			t.Fatalf("expected action update, got %v", frame.Kind)
		}
		change, err := peb.DecodeActionChange(frame.Payload)
		if err != nil || change.Remove || change.Action.ID != idleAction.ID || change.Action.Icon != idleAction.Icon {
			t.Fatalf("invalid action update: %+v (%v)", change, err)
		}
		return change.Action
	}
	result := func(id uint32, response peb.Kind) peb.Action {
		t.Helper()
		frame := read()
		var action peb.Action
		if frame.Kind == peb.ActionUpdate {
			action = update(frame)
			frame = read()
		}
		if frame.Kind != response || frame.ID != id {
			t.Fatalf("missing action acknowledgement: %+v", frame)
		}
		if action.ID == "" {
			action = update(read())
		}
		return action
	}
	start := func(id uint32, fromMenu bool) []string {
		t.Helper()
		kind := peb.ActionResponse
		if fromMenu {
			kind = peb.UIResponse
			writeEvent(id, "click", "start", false)
			frame := read()
			closed, err := peb.DecodeUI(frame.Payload)
			if frame.Kind != peb.UIUpdate || err != nil || !closed.Close || closed.ID != bindingsMenuID {
				t.Fatalf("start did not close the menu: %+v (%v)", closed, err)
			}
		} else {
			write(peb.ActionInvoke, id, click)
		}
		if pending := update(read()); pending.Text != "Listening.." || !pending.Disabled || pending.Color != "" {
			t.Fatalf("unexpected pending action: %+v", pending)
		}
		running := result(id, kind)
		port, colon := strings.CutPrefix(running.Text, ":")
		if number, err := strconv.ParseUint(port, 10, 16); !colon || err != nil || number == 0 || running.Disabled || running.Color != runningColor || running.IconColor != runningColor {
			t.Fatalf("unexpected running action: %+v", running)
		}
		endpoints := make([]string, 0, len(addresses))
		for _, ip := range addresses {
			endpoint := net.JoinHostPort(ip.String(), port)
			if !strings.Contains(running.Tooltip, "http://"+endpoint) {
				t.Fatalf("tooltip omitted %s: %q", endpoint, running.Tooltip)
			}
			endpoints = append(endpoints, endpoint)
		}
		select {
		case url := <-opened:
			if !slices.Contains(endpoints, strings.TrimPrefix(url, "http://")) {
				t.Fatalf("opened %q for server at %v", url, endpoints)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("browser did not open")
		}
		return endpoints
	}

	endpoints := start(2, true)
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	t.Run("BrotliWASM", func(t *testing.T) {
		// Brotli-compressed empty WebAssembly module.
		const compressed = "\x8b\x03\x80\x00asm\x01\x00\x00\x00\x03"
		if err := os.WriteFile(filepath.Join(project, "main.wasm.br"), []byte(compressed), 0o600); err != nil {
			t.Fatal(err)
		}
		base := "http://" + endpoints[0]
		response, err := client.Get(base + "/main.wasm.br?v=1")
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(data) != compressed {
			t.Fatalf("unexpected WASM response: %d %x (%v)", response.StatusCode, data, err)
		}
		if response.Header.Get("Content-Type") != "application/wasm" || response.Header.Get("Content-Encoding") != "br" {
			t.Fatalf("unexpected WASM headers: %v", response.Header)
		}
		missing, err := client.Get(base + "/missing.wasm.br")
		if err != nil {
			t.Fatal(err)
		}
		missing.Body.Close()
		if missing.StatusCode != http.StatusNotFound || missing.Header.Get("Content-Encoding") != "" {
			t.Fatalf("unexpected missing WASM response: %d %v", missing.StatusCode, missing.Header)
		}
	})
	for _, endpoint := range endpoints {
		response, err := client.Get("http://" + endpoint)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(data) != index {
			t.Fatalf("unexpected HTTP response from %s: %d %q (%v)", endpoint, response.StatusCode, data, err)
		}
	}
	request, err := http.NewRequest(http.MethodGet, "http://"+endpoints[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "unrelated.example"
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("unexpected HTTP response for unrelated host: %d", response.StatusCode)
	}

	var removed netip.Addr
	if len(addresses) > 1 {
		write(peb.ActionInvoke, 20, menu)
		if ui := readMenu(20); strings.Count(ui.View.HTML, " checked") != len(addresses) || !strings.Contains(ui.View.HTML, "Changes apply on the next start") {
			t.Fatalf("running menu did not retain the selected addresses: %s", ui.View.HTML)
		}
		removed = addresses[0]
		writeEvent(21, "change", removed.String(), false)
		if frame := read(); frame.Kind != peb.UIResponse || frame.ID != 21 {
			t.Fatalf("missing deselection acknowledgement: %+v", frame)
		}
		conn, err := net.DialTimeout("tcp", endpoints[0], time.Second)
		if err != nil {
			t.Fatalf("deselecting %s interrupted the current listener: %v", removed, err)
		}
		conn.Close()
		addresses = addresses[1:]
	}

	write(peb.ActionInvoke, 3, click)
	if idle := result(3, peb.ActionResponse); !idle.Equal(idleAction) {
		t.Fatalf("stop did not restore the idle action: %+v", idle)
	}
	assertClosed := func(address string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			conn, err := net.DialTimeout("tcp", address, time.Second)
			if err != nil {
				return
			}
			conn.Close()
			if time.Now().After(deadline) {
				t.Fatalf("listener %s is still accepting connections", address)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for _, endpoint := range endpoints {
		assertClosed(endpoint)
	}

	fixed := peb.SettingValues{portModeID: json.RawMessage(`"fixed"`), fixedPortID: json.RawMessage(`65536`)}
	configure(31, fixed)
	write(peb.ActionInvoke, 32, click)
	if frame := read(); frame.Kind != peb.Failure || frame.ID != 32 {
		t.Fatalf("accepted out-of-range fixed port: %+v", frame)
	}
	reservation, err := net.Listen("tcp", net.JoinHostPort(addresses[0].String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(reservation.Addr().(*net.TCPAddr).Port)
	reservation.Close()
	fixed[fixedPortID] = json.RawMessage(port)
	configure(33, fixed)
	endpoints = start(4, false)
	for i, endpoint := range endpoints {
		if want := net.JoinHostPort(addresses[i].String(), port); endpoint != want {
			t.Fatalf("endpoint = %s, want %s", endpoint, want)
		}
	}
	if removed.IsValid() {
		assertClosed(net.JoinHostPort(removed.String(), port))
	}
	write(peb.Shutdown, 0, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range endpoints {
		assertClosed(endpoint)
	}
}
