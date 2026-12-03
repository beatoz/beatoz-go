package config

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// EthRPCConfig controls the optional Ethereum JSON-RPC HTTP listener.
type EthRPCConfig struct {
	ListenAddress      string   `mapstructure:"laddr"`
	CORSAllowedOrigins []string `mapstructure:"cors_allowed_origins"`
	MaxOpenConnections int      `mapstructure:"max_open_connections"`
}

func DefaultEthRPCConfig() EthRPCConfig {
	return EthRPCConfig{CORSAllowedOrigins: []string{}, MaxOpenConnections: 64}
}

// Include underscores for local service names used in container networks.
var ethRPCHostname = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*\.?$`)

func (c *EthRPCConfig) NormalizeAndValidate() error {
	if c.ListenAddress != "" {
		if err := validateListenAddress(strings.TrimPrefix(c.ListenAddress, "tcp://")); err != nil {
			return fmt.Errorf("eth_rpc.laddr %q: %w", c.ListenAddress, err)
		}
	}
	if c.MaxOpenConnections <= 0 {
		return fmt.Errorf("eth_rpc.max_open_connections must be greater than 0")
	}

	origins := make([]string, 0, len(c.CORSAllowedOrigins))
	for _, entry := range c.CORSAllowedOrigins {
		origin := strings.TrimSpace(entry)
		if strings.IndexFunc(origin, unicode.IsControl) >= 0 {
			return fmt.Errorf("eth_rpc.cors_allowed_origins contains a control character in %q", origin)
		}
		if origin != "" {
			origins = append(origins, origin)
		}
	}
	c.CORSAllowedOrigins = origins
	return nil
}

func validateListenAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if strings.HasPrefix(address, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || strings.ContainsAny(ip.Zone(), " /,?#\t\r\n") {
			return fmt.Errorf("invalid IPv6 host %q", host)
		}
	} else if host != "" && !ethRPCHostname.MatchString(host) {
		return fmt.Errorf("invalid host %q", host)
	}
	if port == "" {
		return fmt.Errorf("missing TCP port")
	}
	_, err = net.LookupPort("tcp", port)
	return err
}

func (c EthRPCConfig) tomlSection() string {
	origins := make([]string, len(c.CORSAllowedOrigins))
	for i, origin := range c.CORSAllowedOrigins {
		origins[i] = strconv.Quote(origin)
	}
	return fmt.Sprintf("\n# Ethereum JSON-RPC over HTTP. An empty listen address disables the server.\n[eth_rpc]\nladdr = %q\ncors_allowed_origins = [%s]\nmax_open_connections = %d\n",
		c.ListenAddress, strings.Join(origins, ", "), c.MaxOpenConnections)
}
