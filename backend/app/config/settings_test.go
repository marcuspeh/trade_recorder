package config

import (
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string {
	return func(key string) string { return m[key] }
}

func TestLoadDefaults(t *testing.T) {
	got, err := LoadFrom(envMap(nil))
	if err != nil {
		t.Fatalf("LoadFrom returned error: %v", err)
	}

	want := Settings{
		Port:             8000,
		MySQLHost:        "localhost",
		MySQLPort:        3306,
		MySQLUser:        "trade_tracker",
		MySQLPassword:    "trade_tracker_password",
		MySQLDatabase:    "trade_tracker",
		MarketDataURL:    "http://localhost:3556",
		ValuationTime:    "16:30",
		RetryInterval:    15 * time.Minute,
		LogKafkaBrokers:  "logging-kafka:9092",
		LogTopic:         "logs",
		LogProject:       "trade-tracker",
		LogAsyncCapacity: 4096,
		LogFlushInterval: time.Second,
		LogLevel:         "INFO",
		LogDisabled:      false,
	}
	if got != want {
		t.Errorf("defaults mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestLoadOverrides(t *testing.T) {
	env := map[string]string{
		"TRADE_TRACKER_PORT": "9001",
		"MYSQL_HOST":         "mysql",
		"MYSQL_PORT":         "3307",
		"MYSQL_USER":         "custom_user",
		"MYSQL_PASSWORD":     "p@ss:w/ord",
		"MYSQL_DATABASE":     "custom_db",
		"MARKETDATA_URL":     "http://market-data-service:3556",
		"VALUATION_TIME":     "16:45",
		"RETRY_INTERVAL":     "5m30s",
		"LOG_KAFKA_BROKERS":  "kafka:9092",
		"LOG_TOPIC":          "custom-logs",
		"LOG_PROJECT":        "custom-project",
		"LOG_ASYNC_CAPACITY": "1024",
		"LOG_FLUSH_INTERVAL": "0.5",
		"LOG_LEVEL":          "debug",
		"LOG_DISABLED":       "1",
	}

	got, err := LoadFrom(envMap(env))
	if err != nil {
		t.Fatalf("LoadFrom returned error: %v", err)
	}

	want := Settings{
		Port:             9001,
		MySQLHost:        "mysql",
		MySQLPort:        3307,
		MySQLUser:        "custom_user",
		MySQLPassword:    "p@ss:w/ord",
		MySQLDatabase:    "custom_db",
		MarketDataURL:    "http://market-data-service:3556",
		ValuationTime:    "16:45",
		RetryInterval:    5*time.Minute + 30*time.Second,
		LogKafkaBrokers:  "kafka:9092",
		LogTopic:         "custom-logs",
		LogProject:       "custom-project",
		LogAsyncCapacity: 1024,
		LogFlushInterval: 500 * time.Millisecond,
		LogLevel:         "DEBUG",
		LogDisabled:      true,
	}
	if got != want {
		t.Errorf("overrides mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestLoadBoolAndLevelNormalisation(t *testing.T) {
	tests := []struct {
		name       string
		env        map[string]string
		wantLevel  string
		wantDisabl bool
	}{
		{name: "true literal", env: map[string]string{"LOG_DISABLED": "true"}, wantLevel: "INFO", wantDisabl: true},
		{name: "false literal", env: map[string]string{"LOG_DISABLED": "FALSE"}, wantLevel: "INFO", wantDisabl: false},
		{name: "zero", env: map[string]string{"LOG_DISABLED": "0"}, wantLevel: "INFO", wantDisabl: false},
		{name: "on", env: map[string]string{"LOG_DISABLED": "on"}, wantLevel: "INFO", wantDisabl: true},
		{name: "warning normalised", env: map[string]string{"LOG_LEVEL": "WARNING"}, wantLevel: "WARN", wantDisabl: false},
		{name: "mixed case level", env: map[string]string{"LOG_LEVEL": "Error"}, wantLevel: "ERROR", wantDisabl: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadFrom(envMap(tt.env))
			if err != nil {
				t.Fatalf("LoadFrom returned error: %v", err)
			}
			if got.LogLevel != tt.wantLevel {
				t.Errorf("LogLevel = %q, want %q", got.LogLevel, tt.wantLevel)
			}
			if got.LogDisabled != tt.wantDisabl {
				t.Errorf("LogDisabled = %v, want %v", got.LogDisabled, tt.wantDisabl)
			}
		})
	}
}

func TestLoadEmptyValuesUseDefaults(t *testing.T) {
	env := map[string]string{
		"TRADE_TRACKER_PORT": "",
		"MYSQL_PORT":         "",
		"RETRY_INTERVAL":     "   ",
		"LOG_ASYNC_CAPACITY": "  ",
		"LOG_FLUSH_INTERVAL": "",
		"LOG_LEVEL":          " ",
		"LOG_DISABLED":       "",
	}
	got, err := LoadFrom(envMap(env))
	if err != nil {
		t.Fatalf("LoadFrom returned error: %v", err)
	}
	if got.Port != defaultPort || got.MySQLPort != defaultMySQLPort ||
		got.RetryInterval != defaultRetryInterval ||
		got.LogAsyncCapacity != defaultLogAsyncCapacity ||
		got.LogFlushInterval != defaultLogFlushInterval ||
		got.LogLevel != defaultLogLevel || got.LogDisabled != defaultLogDisabled {
		t.Errorf("empty env vars did not fall back to defaults: %+v", got)
	}
}

func TestLoadLogAsyncCapacityAllowsZero(t *testing.T) {
	got, err := LoadFrom(envMap(map[string]string{"LOG_ASYNC_CAPACITY": "0"}))
	if err != nil {
		t.Fatalf("LoadFrom returned error: %v", err)
	}
	if got.LogAsyncCapacity != 0 {
		t.Errorf("LogAsyncCapacity = %d, want 0", got.LogAsyncCapacity)
	}
}

func TestLoadInvalidValues(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantKey string
	}{
		{name: "non-numeric app port", env: map[string]string{"TRADE_TRACKER_PORT": "abc"}, wantKey: "TRADE_TRACKER_PORT"},
		{name: "app port zero", env: map[string]string{"TRADE_TRACKER_PORT": "0"}, wantKey: "TRADE_TRACKER_PORT"},
		{name: "app port too large", env: map[string]string{"TRADE_TRACKER_PORT": "65536"}, wantKey: "TRADE_TRACKER_PORT"},
		{name: "non-numeric mysql port", env: map[string]string{"MYSQL_PORT": "3306x"}, wantKey: "MYSQL_PORT"},
		{name: "mysql port negative", env: map[string]string{"MYSQL_PORT": "-1"}, wantKey: "MYSQL_PORT"},
		{name: "mysql host blank", env: map[string]string{"MYSQL_HOST": "   "}, wantKey: "MYSQL_HOST"},
		{name: "mysql user blank", env: map[string]string{"MYSQL_USER": "   "}, wantKey: "MYSQL_USER"},
		{name: "mysql database blank", env: map[string]string{"MYSQL_DATABASE": "   "}, wantKey: "MYSQL_DATABASE"},
		{name: "marketdata url missing scheme", env: map[string]string{"MARKETDATA_URL": "market-data-service:3556"}, wantKey: "MARKETDATA_URL"},
		{name: "marketdata url bad scheme", env: map[string]string{"MARKETDATA_URL": "ftp://example.com"}, wantKey: "MARKETDATA_URL"},
		{name: "marketdata url no host", env: map[string]string{"MARKETDATA_URL": "http://"}, wantKey: "MARKETDATA_URL"},
		{name: "bad valuation time", env: map[string]string{"VALUATION_TIME": "25:00"}, wantKey: "VALUATION_TIME"},
		{name: "valuation time with seconds", env: map[string]string{"VALUATION_TIME": "16:30:00"}, wantKey: "VALUATION_TIME"},
		{name: "bad retry interval", env: map[string]string{"RETRY_INTERVAL": "fifteen"}, wantKey: "RETRY_INTERVAL"},
		{name: "zero retry interval", env: map[string]string{"RETRY_INTERVAL": "0s"}, wantKey: "RETRY_INTERVAL"},
		{name: "negative retry interval", env: map[string]string{"RETRY_INTERVAL": "-5m"}, wantKey: "RETRY_INTERVAL"},
		{name: "multiple log kafka brokers", env: map[string]string{"LOG_KAFKA_BROKERS": "kafka1:9092,kafka2:9092"}, wantKey: "LOG_KAFKA_BROKERS"},
		{name: "log kafka broker missing port", env: map[string]string{"LOG_KAFKA_BROKERS": "kafka1"}, wantKey: "LOG_KAFKA_BROKERS"},
		{name: "log kafka broker missing host", env: map[string]string{"LOG_KAFKA_BROKERS": ":9092"}, wantKey: "LOG_KAFKA_BROKERS"},
		{name: "log kafka broker bad port", env: map[string]string{"LOG_KAFKA_BROKERS": "kafka:99999"}, wantKey: "LOG_KAFKA_BROKERS"},
		{name: "non-numeric log async capacity", env: map[string]string{"LOG_ASYNC_CAPACITY": "lots"}, wantKey: "LOG_ASYNC_CAPACITY"},
		{name: "negative log async capacity", env: map[string]string{"LOG_ASYNC_CAPACITY": "-1"}, wantKey: "LOG_ASYNC_CAPACITY"},
		{name: "bad log flush interval", env: map[string]string{"LOG_FLUSH_INTERVAL": "fast"}, wantKey: "LOG_FLUSH_INTERVAL"},
		{name: "duration syntax log flush interval", env: map[string]string{"LOG_FLUSH_INTERVAL": "1s"}, wantKey: "LOG_FLUSH_INTERVAL"},
		{name: "zero log flush interval", env: map[string]string{"LOG_FLUSH_INTERVAL": "0"}, wantKey: "LOG_FLUSH_INTERVAL"},
		{name: "negative log flush interval", env: map[string]string{"LOG_FLUSH_INTERVAL": "-0.5"}, wantKey: "LOG_FLUSH_INTERVAL"},
		{name: "nan log flush interval", env: map[string]string{"LOG_FLUSH_INTERVAL": "NaN"}, wantKey: "LOG_FLUSH_INTERVAL"},
		{name: "inf log flush interval", env: map[string]string{"LOG_FLUSH_INTERVAL": "Inf"}, wantKey: "LOG_FLUSH_INTERVAL"},
		{name: "bad log level", env: map[string]string{"LOG_LEVEL": "TRACE"}, wantKey: "LOG_LEVEL"},
		{name: "bad log disabled", env: map[string]string{"LOG_DISABLED": "maybe"}, wantKey: "LOG_DISABLED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadFrom(envMap(tt.env))
			if err == nil {
				t.Fatalf("LoadFrom succeeded with %+v, want error", got)
			}
			if got != (Settings{}) {
				t.Errorf("LoadFrom returned non-zero settings on error: %+v", got)
			}
			if !strings.Contains(err.Error(), tt.wantKey) {
				t.Errorf("error %q does not mention %s", err.Error(), tt.wantKey)
			}
		})
	}
}

func TestLoadReportsAllErrors(t *testing.T) {
	env := map[string]string{
		"TRADE_TRACKER_PORT": "abc",
		"RETRY_INTERVAL":     "nope",
		"LOG_LEVEL":          "LOUD",
	}
	_, err := LoadFrom(envMap(env))
	if err == nil {
		t.Fatal("LoadFrom succeeded, want error")
	}
	msg := err.Error()
	for _, key := range []string{"TRADE_TRACKER_PORT", "RETRY_INTERVAL", "LOG_LEVEL"} {
		if !strings.Contains(msg, key) {
			t.Errorf("error %q does not mention %s", msg, key)
		}
	}
}

func TestDSN(t *testing.T) {
	tests := []struct {
		name     string
		settings Settings
		want     string
	}{
		{
			name: "example env values",
			settings: Settings{
				MySQLHost:     "mysql",
				MySQLPort:     3306,
				MySQLUser:     "trade_tracker",
				MySQLPassword: "trade_tracker_password",
				MySQLDatabase: "trade_tracker",
			},
			want: "trade_tracker:trade_tracker_password@tcp(mysql:3306)/trade_tracker?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27",
		},
		{
			name: "custom port and special characters in password",
			settings: Settings{
				MySQLHost:     "127.0.0.1",
				MySQLPort:     3307,
				MySQLUser:     "app",
				MySQLPassword: "p@ss:w/ord",
				MySQLDatabase: "trade_tracker_test",
			},
			want: "app:p@ss:w/ord@tcp(127.0.0.1:3307)/trade_tracker_test?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.settings.DSN(); got != tt.want {
				t.Errorf("DSN() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDSNFromLoadedSettings(t *testing.T) {
	env := map[string]string{
		"MYSQL_HOST":     "db.internal",
		"MYSQL_PORT":     "3308",
		"MYSQL_USER":     "u",
		"MYSQL_PASSWORD": "secret",
		"MYSQL_DATABASE": "tt",
	}
	s, err := LoadFrom(envMap(env))
	if err != nil {
		t.Fatalf("LoadFrom returned error: %v", err)
	}
	want := "u:secret@tcp(db.internal:3308)/tt?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27"
	if got := s.DSN(); got != want {
		t.Errorf("DSN() = %q, want %q", got, want)
	}
}
