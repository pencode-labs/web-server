package main

import (
	"errors"
	"fmt"
	"html"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/pencode-labs/pencode/peb"
)

const bindingsMenuID = "bindings"

var bindingsAction = peb.Action{
	ID:       serverActionID + ".context-menu",
	Text:     "Listening Addresses",
	Location: peb.Command,
}

const bindingsCSS = `
.binding, .binding-note { padding: 6px 10px; }
.binding { display: flex; align-items: center; gap: 8px; cursor: pointer; }
.binding:hover, .binding:focus-within { background: var(--vscode-list-hoverBackground); }
.binding input {
    flex: 0 0 16px;
    width: 16px;
    height: 16px;
    color: var(--vscode-button-foreground);
    background: var(--vscode-settings-dropdownBackground);
    border: 1px solid var(--vscode-settings-dropdownBorder);
    border-radius: 3px;
    cursor: pointer;
}
.binding input:checked { background: var(--vscode-button-background); border-color: var(--vscode-button-background); }
.binding input:focus-visible { outline: 1px solid var(--vscode-focusBorder); }
.binding-note { color: var(--vscode-descriptionForeground); }
.binding-start[role="menuitem"] {
    display: block;
    width: calc(100% - 20px);
    min-height: 32px;
    margin: 6px 10px;
    padding: 6px 12px;
    box-sizing: border-box;
    border: 1px solid var(--vscode-button-border);
    border-radius: 6px;
    color: var(--vscode-button-foreground);
    background: var(--vscode-button-background);
    text-align: center;
    cursor: pointer;
}
.binding-start[role="menuitem"]:hover { background: var(--vscode-button-hoverBackground); }
.binding-start[role="menuitem"]:focus-visible { outline: 1px solid var(--vscode-focusBorder); outline-offset: 1px; }
`

func localIPs() ([]netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var addresses []netip.Addr
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		assigned, err := iface.Addrs()
		if err != nil {
			return nil, err
		}
		for _, address := range assigned {
			network, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(network.IP)
			if !ok || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			ip = ip.Unmap()
			if ip.Is6() && ip.IsLinkLocalUnicast() {
				ip = ip.WithZone(strconv.Itoa(iface.Index))
			}
			addresses = append(addresses, ip)
		}
	}
	slices.SortFunc(addresses, netip.Addr.Compare)
	return slices.Compact(addresses), nil
}

// showBindings and start share the selection protected by mu.
func (s *serverSession) showBindings(action peb.ActionContext) error {
	addresses, err := localIPs()
	if err != nil {
		return fmt.Errorf("list listening addresses: %w", err)
	}
	s.available = addresses
	s.selected = slices.DeleteFunc(s.selected, func(ip netip.Addr) bool {
		_, found := slices.BinarySearchFunc(addresses, ip, netip.Addr.Compare)
		return !found
	})
	var markup strings.Builder
	events := make([]peb.EditorBinding, 0, len(addresses)+1)
	for _, ip := range addresses {
		ref := ip.String()
		label := html.EscapeString(ref)
		checked := ""
		if slices.Contains(s.selected, ip) {
			checked = " checked"
		}
		fmt.Fprintf(&markup, `<label class="binding"><input data-ref="%s" type="checkbox"%s><span>%s</span></label>`, label, checked, label)
		events = append(events, peb.EditorBinding{Ref: ref, Kind: "change"})
	}
	switch {
	case len(addresses) == 0:
		markup.WriteString(`<p class="binding-note">No local IP addresses available</p>`)
	case s.stop != nil:
		markup.WriteString(`<p class="binding-note">Changes apply on the next start</p>`)
	default:
		markup.WriteString(`<button class="binding-start" data-ref="start" type="button" role="menuitem">Start Web Server</button>`)
		events = append(events, peb.EditorBinding{Ref: "start", Kind: "click"})
	}
	return s.publisher.Show(peb.UI{
		ID: bindingsMenuID, Title: bindingsAction.Text, Anchor: serverActionID,
		Context: action, Kind: peb.ContextMenu,
		Placement: peb.UIPlacement{Mode: peb.PositionAnchorAbove},
		View:      &peb.EditorView{HTML: markup.String(), CSS: bindingsCSS, Events: events},
	})
}

func (s *serverSession) menuEvent(event peb.UIEvent) error {
	if event.ID != bindingsMenuID {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch event.Event.Kind {
	case "change":
		ip, err := netip.ParseAddr(event.Event.Ref)
		if err != nil {
			return nil
		}
		if _, found := slices.BinarySearchFunc(s.available, ip, netip.Addr.Compare); !found {
			return nil
		}
		index := slices.Index(s.selected, ip)
		if event.Event.Checked && index < 0 {
			s.selected = append(s.selected, ip)
		} else if !event.Event.Checked && index >= 0 {
			s.selected = slices.Delete(s.selected, index, index+1)
		}
	case "click":
		if event.Event.Ref != "start" || s.stop != nil {
			return nil
		}
		if len(s.selected) == 0 {
			return errors.New("select at least one listening address")
		}
		return s.start(event.Context.ProjectPath, true)
	}
	return nil
}
