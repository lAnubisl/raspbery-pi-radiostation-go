package radio

import (
	"fmt"
	"net"
	"strconv"
	"time"
)

type Config struct {
	MusicDir, ListenAddr, Mode, LogLevel string
	MaxListeners                         int
	WriteTimeout                         time.Duration
}

func LoadConfig(get func(string) string) (Config, error) {
	value := func(k, fallback string) string {
		if v := get(k); v != "" {
			return v
		}
		return fallback
	}
	c := Config{MusicDir: get("RADIO_MUSIC_DIR"), ListenAddr: value("RADIO_LISTEN_ADDR", ":8000"), Mode: value("RADIO_PLAYLIST_MODE", "sequential"), LogLevel: value("RADIO_LOG_LEVEL", "info")}
	if c.MusicDir == "" {
		return c, fmt.Errorf("RADIO_MUSIC_DIR is required")
	}
	if c.Mode != "sequential" && c.Mode != "shuffle" {
		return c, fmt.Errorf("RADIO_PLAYLIST_MODE must be sequential or shuffle")
	}
	if c.LogLevel != "info" && c.LogLevel != "debug" {
		return c, fmt.Errorf("RADIO_LOG_LEVEL must be info or debug")
	}
	host, port, err := net.SplitHostPort(c.ListenAddr)
	if err != nil {
		return c, fmt.Errorf("RADIO_LISTEN_ADDR: %w", err)
	}
	if webPort := get("RADIO_WEB_PORT"); webPort != "" {
		p, err := strconv.Atoi(webPort)
		if err != nil || p < 1 || p > 65535 {
			return c, fmt.Errorf("RADIO_WEB_PORT must be a port 1..65535")
		}
		port = strconv.Itoa(p)
		c.ListenAddr = net.JoinHostPort(host, port)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 || (host != "" && net.ParseIP(host) == nil && host != "localhost") {
		return c, fmt.Errorf("RADIO_LISTEN_ADDR must contain an IP address (or localhost) and port 1..65535")
	}
	c.MaxListeners, err = strconv.Atoi(value("RADIO_MAX_LISTENERS", "5"))
	if err != nil || c.MaxListeners < 1 || c.MaxListeners > 1024 {
		return c, fmt.Errorf("RADIO_MAX_LISTENERS must be 1..1024")
	}
	c.WriteTimeout, err = time.ParseDuration(value("RADIO_WRITE_TIMEOUT", "5s"))
	if err != nil || c.WriteTimeout <= 0 {
		return c, fmt.Errorf("RADIO_WRITE_TIMEOUT must be a positive duration")
	}
	return c, nil
}
