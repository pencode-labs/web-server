package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
	if err != nil || !contributions.ActionService || len(contributions.Actions) != 1 || !contributions.Actions[0].Equal(idleAction) {
		t.Fatalf("invalid registration: %+v (%v)", contributions, err)
	}
	write(peb.ActionActivate, 0, nil)
	click, err := peb.EncodeActionContext(nil, peb.ActionContext{ID: idleAction.ID, ProjectPath: project})
	if err != nil {
		t.Fatal(err)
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
	result := func(id uint32) peb.Action {
		t.Helper()
		frame := read()
		var action peb.Action
		if frame.Kind == peb.ActionUpdate {
			action = update(frame)
			frame = read()
		}
		if frame.Kind != peb.ActionResponse || frame.ID != id {
			t.Fatalf("missing action acknowledgement: %+v", frame)
		}
		if action.ID == "" {
			action = update(read())
		}
		return action
	}
	start := func(id uint32) string {
		t.Helper()
		write(peb.ActionInvoke, id, click)
		if pending := update(read()); pending.Text != "Listening.." || !pending.Disabled || pending.Color != "" {
			t.Fatalf("unexpected pending action: %+v", pending)
		}
		running := result(id)
		port, colon := strings.CutPrefix(running.Text, ":")
		if number, err := strconv.ParseUint(port, 10, 16); !colon || err != nil || number == 0 || running.Disabled || running.Color != runningColor || running.IconColor != runningColor {
			t.Fatalf("unexpected running action: %+v", running)
		}
		address := "127.0.0.1" + running.Text
		select {
		case url := <-opened:
			if url != "http://"+address {
				t.Fatalf("opened %q for server at %q", url, address)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("browser did not open")
		}
		return address
	}

	address := start(2)
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Get("http://" + address)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(data) != index {
		t.Fatalf("unexpected HTTP response: %d %q (%v)", response.StatusCode, data, err)
	}

	write(peb.ActionInvoke, 3, click)
	if idle := result(3); !idle.Equal(idleAction) {
		t.Fatalf("stop did not restore the idle action: %+v", idle)
	}
	assertClosed := func(address string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			conn, err := net.DialTimeout("tcp4", address, time.Second)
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
	assertClosed(address)

	address = start(4)
	write(peb.Shutdown, 0, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertClosed(address)
}
