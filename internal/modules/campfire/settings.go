package campfire

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"talanor/internal/server"
)

// The Chat page of the administration (voice huddles).

const defaultSTUN = "stun:stun.l.google.com:19302"

func (m *Module) addSettings() {
	m.h.AddSettings(server.SettingsSection{
		Title: "Chat", Order: 120,
		Description: "Voice huddles send audio and shared screens through this server on one UDP port (with a TCP fallback on the same port number). Open that port in the firewall and forward it when the server is behind NAT.",
		Fields: []server.SettingField{
			{Key: "huddle_port", Label: "Huddle port", Type: server.SettingNumber, Default: "7882", Restart: true,
				Help: "UDP and TCP port for huddle media. 0 turns huddles off.",
				Validate: func(v string) error {
					if n, _ := strconv.Atoi(v); n < 0 || n > 65535 {
						return errors.New("must be between 0 and 65535")
					}
					return nil
				}},
			{Key: "huddle_ips", Label: "Public IP addresses", Type: server.SettingList, Restart: true, Placeholder: "203.0.113.7",
				Help: "Only needed behind NAT: the public addresses browsers should send media to.",
				Validate: func(v string) error {
					for _, a := range server.SplitList(v) {
						if _, err := netip.ParseAddr(a); err != nil {
							return fmt.Errorf("%q is not an IP address", a)
						}
					}
					return nil
				}},
			{Key: "stun", Label: "STUN servers", Type: server.SettingList, Default: defaultSTUN, Restart: true,
				Help: "Help browsers and the server find their public addresses. \"none\" uses no STUN server."},
		},
	})
}

func optionsFromSettings(h *server.Host) Options {
	o := Options{HuddleIPs: server.SplitList(h.Setting("huddle_ips"))}
	if port, _ := strconv.Atoi(h.Setting("huddle_port")); port > 0 {
		o.HuddleListen = fmt.Sprintf(":%d", port)
	}
	if stun := h.Setting("stun"); !strings.EqualFold(strings.TrimSpace(stun), "none") {
		o.STUN = server.SplitList(stun)
	}
	return o
}
