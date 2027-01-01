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
	c := Config{
		MusicDir:   get("RADIO_MUSIC_DIR"),
		ListenAddr: configValue(get, "RADIO_LISTEN_ADDR", ":8000"),
		Mode:       configValue(get, "RADIO_PLAYLIST_MODE", "sequential"),
		LogLevel:   configValue(get, "RADIO_LOG_LEVEL", "info"),
	}
	if err := validateConfigStrings(c); err != nil {
		return c, err
	}
	if err := configureListenAddr(get, &c); err != nil {
		return c, err
	}
	if err := configureLimits(get, &c); err != nil {
		return c, err
	}
	return c, nil
}

func configValue(get func(string) string, key, fallback string) string {
	if value := get(key); value != "" {
		return value
	}
	return fallback
}

func validateConfigStrings(c Config) error {
	if c.MusicDir == "" {
		return fmt.Errorf("RADIO_MUSIC_DIR is required")
	}
	if c.Mode != "sequential" && c.Mode != "shuffle" {
		return fmt.Errorf("RADIO_PLAYLIST_MODE must be sequential or shuffle")
	}
	if c.LogLevel != "info" && c.LogLevel != "debug" {
		return fmt.Errorf("RADIO_LOG_LEVEL must be info or debug")
	}
	return nil
}

func configureListenAddr(get func(string) string, c *Config) error {
	host, port, err := net.SplitHostPort(c.ListenAddr)
	if err != nil {
		return fmt.Errorf("RADIO_LISTEN_ADDR: %w", err)
	}
	if webPort := get("RADIO_WEB_PORT"); webPort != "" {
		p, err := strconv.Atoi(webPort)
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("RADIO_WEB_PORT must be a port 1..65535")
		}
		port = strconv.Itoa(p)
		c.ListenAddr = net.JoinHostPort(host, port)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 || invalidListenHost(host) {
		return fmt.Errorf("RADIO_LISTEN_ADDR must contain an IP address (or localhost) and port 1..65535")
	}
	return nil
}

func invalidListenHost(host string) bool {
	return host != "" && net.ParseIP(host) == nil && host != "localhost"
}

func configureLimits(get func(string) string, c *Config) error {
	maxListeners, err := strconv.Atoi(configValue(get, "RADIO_MAX_LISTENERS", "5"))
	if err != nil || maxListeners < 1 || maxListeners > 1024 {
		return fmt.Errorf("RADIO_MAX_LISTENERS must be 1..1024")
	}
	c.MaxListeners = maxListeners
	writeTimeout, err := time.ParseDuration(configValue(get, "RADIO_WRITE_TIMEOUT", "5s"))
	if err != nil || writeTimeout <= 0 {
		return fmt.Errorf("RADIO_WRITE_TIMEOUT must be a positive duration")
	}
	c.WriteTimeout = writeTimeout
	return nil
}
