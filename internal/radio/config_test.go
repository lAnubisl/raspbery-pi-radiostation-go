package radio

import (
	"net"
	"testing"
)

func TestWebPortConfig(t *testing.T) {
	for _, tc := range []struct {
		name, addr, port, want string
		invalid                bool
	}{
		{name: "default", want: ":8000"},
		{name: "custom port", port: "8080", want: ":8080"},
		{name: "existing address", addr: "localhost:9000", want: "localhost:9000"},
		{name: "override", addr: "localhost:9000", port: "8080", want: "localhost:8080"},
		{name: "IPv6", addr: net.JoinHostPort(net.IPv6loopback.String(), "9000"), port: "8080", want: net.JoinHostPort(net.IPv6loopback.String(), "8080")},
		{name: "minimum", port: "1", want: ":1"},
		{name: "maximum", port: "65535", want: ":65535"},
		{name: "zero", port: "0", invalid: true},
		{name: "negative", port: "-1", invalid: true},
		{name: "too large", port: "65536", invalid: true},
		{name: "non numeric", port: "http", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"RADIO_MUSIC_DIR": "music", "RADIO_LISTEN_ADDR": tc.addr, "RADIO_WEB_PORT": tc.port}
			c, err := LoadConfig(func(k string) string { return env[k] })
			if tc.invalid {
				if err == nil {
					t.Fatal("accepted invalid web port")
				}
				return
			}
			if err != nil || c.ListenAddr != tc.want {
				t.Fatalf("address = %q, want %q; error = %v", c.ListenAddr, tc.want, err)
			}
		})
	}
}
