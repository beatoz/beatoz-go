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

// EthRPCConfig controls the optional Ethereum JSON-RPC HTTP and WebSocket listeners.
type EthRPCConfig struct {
	ListenAddress      string   `mapstructure:"laddr"`
	CORSAllowedOrigins []string `mapstructure:"cors_allowed_origins"`
	MaxOpenConnections int      `mapstructure:"max_open_connections"`

	WSListenAddress                 string   `mapstructure:"ws_laddr"`
	WSAllowedOrigins                []string `mapstructure:"ws_allowed_origins"`
	WSMaxOpenConnections            int      `mapstructure:"ws_max_open_connections"`
	WSMaxSubscriptionsPerConnection int      `mapstructure:"ws_max_subscriptions_per_connection"`
}

func DefaultEthRPCConfig() EthRPCConfig {
	return EthRPCConfig{
		CORSAllowedOrigins:              []string{},
		MaxOpenConnections:              64,
		WSAllowedOrigins:                []string{},
		WSMaxOpenConnections:            100,
		WSMaxSubscriptionsPerConnection: 100,
	}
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

	// Validate WebSocket settings only when enabled so HTTP-only configs can leave them zero-valued.
	if c.WSListenAddress != "" {
		if err := validateListenAddress(strings.TrimPrefix(c.WSListenAddress, "tcp://")); err != nil {
			return fmt.Errorf("eth_rpc.ws_laddr %q: %w", c.WSListenAddress, err)
		}
		if c.WSMaxOpenConnections <= 0 {
			return fmt.Errorf("eth_rpc.ws_max_open_connections must be greater than 0")
		}
		if c.WSMaxSubscriptionsPerConnection <= 0 {
			return fmt.Errorf("eth_rpc.ws_max_subscriptions_per_connection must be greater than 0")
		}
	}
	corsOrigins, err := normalizeEthOrigins(c.CORSAllowedOrigins, "cors_allowed_origins")
	if err != nil {
		return err
	}
	if c.WSListenAddress != "" {
		wsOrigins, err := normalizeEthOrigins(c.WSAllowedOrigins, "ws_allowed_origins")
		if err != nil {
			return err
		}
		c.WSAllowedOrigins = wsOrigins
	}
	c.CORSAllowedOrigins = corsOrigins
	return nil
}

func normalizeEthOrigins(entries []string, key string) ([]string, error) {
	origins := make([]string, 0, len(entries))
	for _, entry := range entries {
		origin := strings.TrimSpace(entry)
		if strings.IndexFunc(origin, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("eth_rpc.%s contains a control character in %q", key, origin)
		}
		if origin != "" {
			origins = append(origins, origin)
		}
	}
	return origins, nil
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
	quoteOrigins := func(entries []string) string {
		origins := make([]string, len(entries))
		for i, origin := range entries {
			origins[i] = strconv.Quote(origin)
		}
		return strings.Join(origins, ", ")
	}
	return fmt.Sprintf(`
# Ethereum JSON-RPC. An empty listen address disables that transport.
[eth_rpc]
laddr = %q
cors_allowed_origins = [%s]
max_open_connections = %d
# Enabling WebSocket uses one Tendermint rpc.max_subscription_clients slot.
# Example WebSocket listen address: "127.0.0.1:8546".
ws_laddr = %q
# Origins match exactly. "*" allows any origin. Requests without Origin are accepted.
ws_allowed_origins = [%s]
ws_max_open_connections = %d
ws_max_subscriptions_per_connection = %d
`, c.ListenAddress, quoteOrigins(c.CORSAllowedOrigins), c.MaxOpenConnections,
		c.WSListenAddress, quoteOrigins(c.WSAllowedOrigins), c.WSMaxOpenConnections, c.WSMaxSubscriptionsPerConnection)
}
