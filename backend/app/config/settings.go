// Package config loads environment-based service settings.
//
// Every setting has a default so the service can boot for local development
// without an .env file; an empty or unset environment variable falls back to
// the default. Malformed values are rejected with an error naming the
// offending variable.
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort             = 8000
	defaultMySQLHost        = "localhost"
	defaultMySQLPort        = 3306
	defaultMySQLUser        = "trade_tracker"
	defaultMySQLPassword    = "trade_tracker_password"
	defaultMySQLDatabase    = "trade_tracker"
	defaultMarketDataURL    = "http://localhost:3556"
	defaultValuationTime    = "16:30"
	defaultRetryInterval    = 15 * time.Minute
	defaultLogBrokers       = "logging-kafka:9092"
	defaultLogTopic         = "logs"
	defaultLogProject       = "trade-tracker"
	defaultLogAsyncCapacity = 4096
	defaultLogFlushInterval = time.Second
	defaultLogLevel         = "INFO"
	defaultLogDisabled      = false
)

// Settings holds all runtime configuration for the service. Field names map
// to environment variables as documented on each field.
type Settings struct {
	// Port is the HTTP listen port (TRADE_TRACKER_PORT).
	Port int

	// MySQL connection settings (MYSQL_HOST, MYSQL_PORT, MYSQL_USER,
	// MYSQL_PASSWORD, MYSQL_DATABASE).
	MySQLHost     string
	MySQLPort     int
	MySQLUser     string
	MySQLPassword string
	MySQLDatabase string

	// MarketDataURL is the base URL of the market-data-service (MARKETDATA_URL).
	MarketDataURL string
	// ValuationTime is the daily valuation run time in America/New_York,
	// formatted "HH:MM" (VALUATION_TIME).
	ValuationTime string
	// RetryInterval is the dirty-tracker retry drain interval (RETRY_INTERVAL).
	RetryInterval time.Duration

	// Logging SDK settings (LOG_KAFKA_BROKERS, LOG_TOPIC, LOG_PROJECT,
	// LOG_ASYNC_CAPACITY, LOG_FLUSH_INTERVAL, LOG_LEVEL, LOG_DISABLED).
	// LogAsyncCapacity is the async buffer size (0 sends synchronously).
	// LogFlushInterval is parsed from float seconds (e.g. "1.0").
	// LogLevel is uppercase and one of DEBUG, INFO, WARN, ERROR ("WARNING"
	// is normalised to "WARN").
	LogKafkaBrokers  string
	LogTopic         string
	LogProject       string
	LogAsyncCapacity int
	LogFlushInterval time.Duration
	LogLevel         string
	LogDisabled      bool
}

// Load reads settings from the process environment.
func Load() (Settings, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom reads settings using getenv, which must behave like os.Getenv.
func LoadFrom(getenv func(string) string) (Settings, error) {
	var errs []error
	collect := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}

	port, err := parsePort("TRADE_TRACKER_PORT", getenv("TRADE_TRACKER_PORT"), defaultPort)
	collect(err)

	mysqlPort, err := parsePort("MYSQL_PORT", getenv("MYSQL_PORT"), defaultMySQLPort)
	collect(err)

	mysqlHost := envOr(getenv, "MYSQL_HOST", defaultMySQLHost)
	if strings.TrimSpace(mysqlHost) == "" {
		collect(fmt.Errorf("MYSQL_HOST: must not be empty"))
	}
	mysqlUser := envOr(getenv, "MYSQL_USER", defaultMySQLUser)
	if strings.TrimSpace(mysqlUser) == "" {
		collect(fmt.Errorf("MYSQL_USER: must not be empty"))
	}
	mysqlDatabase := envOr(getenv, "MYSQL_DATABASE", defaultMySQLDatabase)
	if strings.TrimSpace(mysqlDatabase) == "" {
		collect(fmt.Errorf("MYSQL_DATABASE: must not be empty"))
	}
	mysqlPassword := envOr(getenv, "MYSQL_PASSWORD", defaultMySQLPassword)

	marketDataURL := strings.TrimSpace(envOr(getenv, "MARKETDATA_URL", defaultMarketDataURL))
	if err := validateURL("MARKETDATA_URL", marketDataURL); err != nil {
		collect(err)
	}

	valuationTime, err := parseClock("VALUATION_TIME", getenv("VALUATION_TIME"), defaultValuationTime)
	collect(err)

	retryInterval, err := parseDuration("RETRY_INTERVAL", getenv("RETRY_INTERVAL"), defaultRetryInterval)
	collect(err)

	logKafkaBrokers, err := parseBroker("LOG_KAFKA_BROKERS", getenv("LOG_KAFKA_BROKERS"), defaultLogBrokers)
	collect(err)

	logAsyncCapacity, err := parseNonNegativeInt("LOG_ASYNC_CAPACITY", getenv("LOG_ASYNC_CAPACITY"), defaultLogAsyncCapacity)
	collect(err)

	logFlushInterval, err := parseSeconds("LOG_FLUSH_INTERVAL", getenv("LOG_FLUSH_INTERVAL"), defaultLogFlushInterval)
	collect(err)

	logLevel, err := parseLogLevel("LOG_LEVEL", getenv("LOG_LEVEL"), defaultLogLevel)
	collect(err)

	logDisabled, err := parseBool("LOG_DISABLED", getenv("LOG_DISABLED"), defaultLogDisabled)
	collect(err)

	if len(errs) > 0 {
		return Settings{}, errors.Join(errs...)
	}

	return Settings{
		Port:             port,
		MySQLHost:        mysqlHost,
		MySQLPort:        mysqlPort,
		MySQLUser:        mysqlUser,
		MySQLPassword:    mysqlPassword,
		MySQLDatabase:    mysqlDatabase,
		MarketDataURL:    marketDataURL,
		ValuationTime:    valuationTime,
		RetryInterval:    retryInterval,
		LogKafkaBrokers:  logKafkaBrokers,
		LogTopic:         envOr(getenv, "LOG_TOPIC", defaultLogTopic),
		LogProject:       envOr(getenv, "LOG_PROJECT", defaultLogProject),
		LogAsyncCapacity: logAsyncCapacity,
		LogFlushInterval: logFlushInterval,
		LogLevel:         logLevel,
		LogDisabled:      logDisabled,
	}, nil
}

// DSN returns the go-sql-driver/mysql DSN for the configured MySQL server.
//
// The driver parses the password as everything between the first ':' and the
// last '@' before the '/', so '@', ':' and '/' in credentials are safe.
//
// time_zone is pinned to '+00:00' (URL-encoded) so server-side defaults such
// as DEFAULT CURRENT_TIMESTAMP(3) write UTC. The numeric offset is used
// instead of the named 'UTC' zone so no MySQL time zone tables are required.
func (s Settings) DSN() string {
	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%%27%%2B00%%3A00%%27",
		s.MySQLUser, s.MySQLPassword, s.MySQLHost, s.MySQLPort, s.MySQLDatabase)
}

func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}

func parsePort(name, raw string, def int) (int, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	p, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid port %q", name, raw)
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("%s: port %d out of range 1-65535", name, p)
	}
	return p, nil
}

func parseClock(name, raw, def string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	t, err := time.Parse("15:04", v)
	if err != nil {
		return "", fmt.Errorf("%s: invalid time %q (want HH:MM)", name, raw)
	}
	return t.Format("15:04"), nil
}

func parseDuration(name, raw string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration %q (e.g. 15m)", name, raw)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s: duration %q must be positive", name, raw)
	}
	return d, nil
}

// parseBroker validates a single Kafka bootstrap address (host:port). The
// logging Go SDK passes the value as one host, so comma-separated broker lists
// are rejected rather than silently treated as one host.
func parseBroker(name, raw, def string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	if strings.ContainsAny(v, ", \t") {
		return "", fmt.Errorf("%s: invalid broker %q (want a single host:port; multiple brokers are not supported by the logging SDK)", name, raw)
	}
	host, portStr, err := net.SplitHostPort(v)
	if err != nil || host == "" {
		return "", fmt.Errorf("%s: invalid broker %q (want host:port)", name, raw)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("%s: invalid broker port in %q", name, raw)
	}
	return v, nil
}

func parseNonNegativeInt(name, raw string, def int) (int, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid integer %q", name, raw)
	}
	if n < 0 {
		return 0, fmt.Errorf("%s: value %d must not be negative", name, n)
	}
	return n, nil
}

// parseSeconds parses a positive number of seconds (e.g. "1.0" or "0.5"),
// matching config_store's LOG_FLUSH_INTERVAL env shape.
func parseSeconds(name, raw string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	seconds, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, fmt.Errorf("%s: invalid seconds %q (want a positive number, e.g. 1.0)", name, raw)
	}
	if seconds <= 0 {
		return 0, fmt.Errorf("%s: seconds %q must be positive", name, raw)
	}
	nanos := seconds * float64(time.Second)
	if nanos > float64(math.MaxInt64) {
		return 0, fmt.Errorf("%s: seconds %q too large", name, raw)
	}
	d := time.Duration(nanos)
	if d <= 0 {
		return 0, fmt.Errorf("%s: seconds %q too small (below 1ns)", name, raw)
	}
	return d, nil
}

func parseLogLevel(name, raw, def string) (string, error) {
	v := strings.ToUpper(strings.TrimSpace(raw))
	if v == "" {
		return def, nil
	}
	switch v {
	case "DEBUG", "INFO", "WARN", "ERROR":
		return v, nil
	case "WARNING":
		return "WARN", nil
	default:
		return "", fmt.Errorf("%s: invalid log level %q (want DEBUG, INFO, WARN, ERROR)", name, raw)
	}
}

func parseBool(name, raw string, def bool) (bool, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return def, nil
	}
	switch v {
	case "1", "true", "t", "yes", "y", "on":
		return true, nil
	case "0", "false", "f", "no", "n", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s: invalid boolean %q (want 1/0, true/false)", name, raw)
	}
}

func validateURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: invalid URL %q: %v", name, raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s: invalid URL %q (want http:// or https://)", name, raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%s: invalid URL %q (missing host)", name, raw)
	}
	return nil
}
