package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	loggingsdk "github.com/marcuspeh/logging/sdk/go"

	"github.com/marcuspeh/trade_recorder/backend/app/config"
)

var logIDPattern = regexp.MustCompile(`^\d{8}-\d{4}-[0-9a-z]{6}$`)

func loadTestSettings(t *testing.T, env map[string]string) config.Settings {
	t.Helper()
	settings, err := config.LoadFrom(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("config.LoadFrom: %v", err)
	}
	return settings
}

// resetLoggingForTest clears package logging state before a test and shuts it
// down and restores the default logger afterwards.
func resetLoggingForTest(t *testing.T) {
	t.Helper()
	prevDefault := slog.Default()
	if err := shutdownLogging(); err != nil {
		t.Fatalf("shutdownLogging: %v", err)
	}
	t.Cleanup(func() {
		if err := shutdownLogging(); err != nil {
			t.Errorf("shutdownLogging cleanup: %v", err)
		}
		slog.SetDefault(prevDefault)
	})
}

func loggingClientSnapshot() *loggingsdk.Client {
	loggingMu.Lock()
	defer loggingMu.Unlock()
	return loggingClient
}

func decodeLogLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("decode log line %q: %v", line, err)
	}
	return entry
}

func TestSetupLoggingInstallsStdoutLogger(t *testing.T) {
	resetLoggingForTest(t)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	prevStdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = prevStdout }()

	settings := loadTestSettings(t, map[string]string{"LOG_DISABLED": "1"})
	logger := setupLogging(settings)
	logger.Info("hello stdout", "service", "trade-tracker")

	os.Stdout = prevStdout
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	r.Close()

	if slog.Default() != logger {
		t.Fatal("setupLogging did not install the default logger")
	}
	entry := decodeLogLine(t, strings.TrimSpace(string(out)))
	if entry["msg"] != "hello stdout" {
		t.Errorf("msg = %v, want hello stdout", entry["msg"])
	}
	if entry["level"] != "INFO" {
		t.Errorf("level = %v, want INFO", entry["level"])
	}
	if entry["service"] != "trade-tracker" {
		t.Errorf("service = %v, want trade-tracker", entry["service"])
	}
}

func TestSetupLoggingRespectsLogLevel(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED": "1",
		"LOG_LEVEL":    "WARN",
	})
	logger := setupLoggingTo(settings, &buf)
	logger.Debug("debug")
	logger.Info("info")
	logger.Warn("warn")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("got %d log lines, want 1: %q", len(lines), buf.String())
	}
	entry := decodeLogLine(t, lines[0])
	if entry["msg"] != "warn" || entry["level"] != "WARN" {
		t.Errorf("entry = %v, want WARN warn", entry)
	}
}

func TestParseSlogLevel(t *testing.T) {
	tests := []struct {
		in   string
		want slog.Level
	}{
		{in: "DEBUG", want: slog.LevelDebug},
		{in: "info", want: slog.LevelInfo},
		{in: "WARN", want: slog.LevelWarn},
		{in: "WARNING", want: slog.LevelWarn},
		{in: " Error ", want: slog.LevelError},
		{in: "unknown", want: slog.LevelInfo},
	}
	for _, tt := range tests {
		if got := parseSlogLevel(tt.in); got != tt.want {
			t.Errorf("parseSlogLevel(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestSetupLoggingDisabledIsNoOp(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{"LOG_DISABLED": "1"})
	logger := setupLoggingTo(settings, &buf)
	if logger == nil {
		t.Fatal("setupLoggingTo returned nil logger")
	}
	if client := loggingClientSnapshot(); client != nil {
		t.Fatalf("disabled logging created an SDK client for project %q", client.Project())
	}
	if _, ok := logger.Handler().(*logIDHandler); !ok {
		t.Fatalf("disabled handler = %T, want stdout-only *logIDHandler", logger.Handler())
	}
	if err := shutdownLogging(); err != nil {
		t.Fatalf("shutdownLogging: %v", err)
	}
}

func TestSetupLoggingEnabledBuildsClientAndCloses(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED":       "0",
		"LOG_KAFKA_BROKERS":  "127.0.0.1:1",
		"LOG_PROJECT":        "trade-tracker-test",
		"LOG_ASYNC_CAPACITY": "32",
		"LOG_FLUSH_INTERVAL": "0.05",
	})
	logger := setupLoggingTo(settings, &buf)

	client := loggingClientSnapshot()
	if client == nil {
		t.Fatal("enabled logging did not construct an SDK client")
	}
	if got := client.Project(); got != "trade-tracker-test" {
		t.Errorf("client project = %q, want trade-tracker-test", got)
	}
	fanout, ok := logger.Handler().(*fanoutHandler)
	if !ok {
		t.Fatalf("handler = %T, want *fanoutHandler", logger.Handler())
	}
	if len(fanout.handlers) != 2 {
		t.Fatalf("fanout has %d handlers, want 2 (stdout + SDK)", len(fanout.handlers))
	}

	if err := shutdownLogging(); err != nil {
		t.Fatalf("shutdownLogging: %v", err)
	}
	if client := loggingClientSnapshot(); client != nil {
		t.Fatal("shutdownLogging did not clear the client")
	}
	if err := shutdownLogging(); err != nil {
		t.Fatalf("second shutdownLogging: %v", err)
	}

	// Shutdown releases state so setup can run again (e.g. in tests).
	logger = setupLoggingTo(settings, &buf)
	if logger == nil || loggingClientSnapshot() == nil {
		t.Fatal("setupLogging after shutdown did not re-initialise")
	}
}

func TestLoggingAfterShutdownDoesNotPanicAndStaysStdoutOnly(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED":       "0",
		"LOG_KAFKA_BROKERS":  "127.0.0.1:1",
		"LOG_ASYNC_CAPACITY": "0", // sync mode: calling a closed client panics
		"LOG_PROJECT":        "trade-tracker-shutdown",
	})
	logger := setupLoggingTo(settings, &buf)
	retained := logger.With("component", "retained")

	if err := shutdownLogging(); err != nil {
		t.Fatalf("shutdownLogging: %v", err)
	}
	// Both the package default and loggers retained by callers must remain safe.
	slog.Default().Info("after shutdown via default")
	retained.Info("after shutdown via retained")

	if _, ok := slog.Default().Handler().(*logIDHandler); !ok {
		t.Fatalf("default handler after shutdown = %T, want stdout-only *logIDHandler", slog.Default().Handler())
	}
	out := buf.String()
	if !strings.Contains(out, "after shutdown via default") || !strings.Contains(out, "after shutdown via retained") {
		t.Errorf("post-shutdown logs missing from stdout: %q", out)
	}
}

func TestSetupLoggingWarnsOnUnsupportedLogTopic(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED":      "0",
		"LOG_KAFKA_BROKERS": "127.0.0.1:1",
		"LOG_TOPIC":         "custom-logs",
		"LOG_PROJECT":       "trade-tracker-topic",
	})
	setupLoggingTo(settings, &buf)

	if !strings.Contains(buf.String(), "LOG_TOPIC is not supported") {
		t.Errorf("missing LOG_TOPIC warning in stdout: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "custom-logs") {
		t.Errorf("warning does not name the configured topic: %q", buf.String())
	}
}

func TestSetupLoggingIsIdempotent(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED":      "0",
		"LOG_KAFKA_BROKERS": "127.0.0.1:1",
		"LOG_PROJECT":       "trade-tracker-idempotent",
	})
	first := setupLoggingTo(settings, &buf)
	firstClient := loggingClientSnapshot()

	second := setupLoggingTo(settings, &buf)
	if second != first {
		t.Fatal("second setup returned a different logger")
	}
	if loggingClientSnapshot() != firstClient {
		t.Fatal("second setup rebuilt the SDK client")
	}
	fanout, ok := first.Handler().(*fanoutHandler)
	if !ok || len(fanout.handlers) != 2 {
		t.Fatalf("handler = %T, want a 2-handler fanout", first.Handler())
	}
}

func TestSetupLoggingSDKErrorFallsBackToStdout(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED":      "0",
		"LOG_KAFKA_BROKERS": "",
		"LOG_PROJECT":       "trade-tracker-fallback",
	})
	// Force an empty broker list past LoadFrom's defaulting.
	settings.LogKafkaBrokers = ""

	logger := setupLoggingTo(settings, &buf)
	if client := loggingClientSnapshot(); client != nil {
		t.Fatal("SDK construction error still produced a client")
	}
	if _, ok := logger.Handler().(*logIDHandler); !ok {
		t.Fatalf("fallback handler = %T, want stdout-only *logIDHandler", logger.Handler())
	}
	if !strings.Contains(buf.String(), "logging SDK unavailable") {
		t.Errorf("fallback warning not written to stdout: %q", buf.String())
	}
}

func TestStdoutLoggerIncludesCorrelationID(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{"LOG_DISABLED": "1"})
	logger := setupLoggingTo(settings, &buf)

	ctx, id := withLogIDScope(context.Background(), "req-123")
	logger.InfoContext(ctx, "handled", "route", "/healthz")
	logger.InfoContext(ctx, "explicit", "log_id", "custom")
	logger.Info("no correlation")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d log lines, want 3: %q", len(lines), buf.String())
	}

	withID := decodeLogLine(t, lines[0])
	if withID["log_id"] != id {
		t.Errorf("log_id = %v, want %s", withID["log_id"], id)
	}
	if withID["route"] != "/healthz" {
		t.Errorf("route = %v, want /healthz", withID["route"])
	}

	explicit := decodeLogLine(t, lines[1])
	if explicit["log_id"] != "custom" {
		t.Errorf("explicit log_id = %v, want custom", explicit["log_id"])
	}

	withoutID := decodeLogLine(t, lines[2])
	if _, ok := withoutID["log_id"]; ok {
		t.Errorf("unexpected log_id on unscoped record: %v", withoutID)
	}
}

func TestWithLogIDScope(t *testing.T) {
	if got := logIDFromContext(context.Background()); got != "" {
		t.Fatalf("logIDFromContext(background) = %q, want empty", got)
	}

	ctx, id := withLogIDScope(context.Background(), "")
	if !logIDPattern.MatchString(id) {
		t.Fatalf("generated id %q does not match SDK format", id)
	}
	if got := logIDFromContext(ctx); got != id {
		t.Fatalf("logIDFromContext = %q, want %q", got, id)
	}
	if got, ok := ctx.Value(loggingsdk.LogIDKey).(string); !ok || got != id {
		t.Fatalf("ctx SDK log id = %v, want %q", ctx.Value(loggingsdk.LogIDKey), id)
	}

	// Nested scopes reuse the bound id, even when a new one is requested.
	nestedCtx, nestedID := withLogIDScope(ctx, "ignored-id")
	if nestedID != id || logIDFromContext(nestedCtx) != id {
		t.Fatalf("nested scope id = %q, want reused %q", nestedID, id)
	}

	explicitCtx, explicitID := withLogIDScope(context.Background(), "caller-supplied-42")
	if explicitID != "caller-supplied-42" || logIDFromContext(explicitCtx) != "caller-supplied-42" {
		t.Fatalf("explicit scope id = %q, want caller-supplied-42", explicitID)
	}

	nilCtx, nilID := withLogIDScope(nil, "from-nil")
	if nilID != "from-nil" || logIDFromContext(nilCtx) != "from-nil" {
		t.Fatalf("nil ctx scope id = %q, want from-nil", nilID)
	}
}

func TestSetupLoggingConcurrentSetupIsSafe(t *testing.T) {
	resetLoggingForTest(t)

	var buf bytes.Buffer
	settings := loadTestSettings(t, map[string]string{
		"LOG_DISABLED":       "0",
		"LOG_KAFKA_BROKERS":  "127.0.0.1:1",
		"LOG_PROJECT":        "trade-tracker-race",
		"LOG_ASYNC_CAPACITY": "8",
	})
	const workers = 16
	loggers := make([]*slog.Logger, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			loggers[i] = setupLoggingTo(settings, &buf)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 1; i < workers; i++ {
		if loggers[i] != loggers[0] {
			t.Fatalf("goroutine %d got a different logger", i)
		}
	}
	if loggingClientSnapshot() == nil {
		t.Fatal("concurrent setup did not construct a client")
	}
	fanout, ok := loggers[0].Handler().(*fanoutHandler)
	if !ok || len(fanout.handlers) != 2 {
		t.Fatalf("handler = %T, want a 2-handler fanout", loggers[0].Handler())
	}
}

type testSlogHandler struct {
	mu    sync.Mutex
	min   slog.Level
	count int
	err   error
}

func (h *testSlogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.min
}

func (h *testSlogHandler) Handle(_ context.Context, _ slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.count++
	return h.err
}

func (h *testSlogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *testSlogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *testSlogHandler) getCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

func TestFanoutHandlerDispatchesToAllHandlers(t *testing.T) {
	stdout := &testSlogHandler{}
	sdk := &testSlogHandler{}
	logger := slog.New(newFanoutHandler(stdout, sdk))
	logger.Info("hello", "k", "v")

	if stdout.getCount() != 1 || sdk.getCount() != 1 {
		t.Fatalf("counts = stdout %d, sdk %d; want 1, 1", stdout.getCount(), sdk.getCount())
	}
}

func TestFanoutHandlerRespectsLevelsAndIsolatesErrors(t *testing.T) {
	first := &testSlogHandler{min: slog.LevelInfo, err: errors.New("boom")}
	second := &testSlogHandler{min: slog.LevelError}
	h := newFanoutHandler(first, second)
	ctx := context.Background()

	if h.Enabled(ctx, slog.LevelDebug) {
		t.Error("Enabled(DEBUG) = true, want false")
	}
	if !h.Enabled(ctx, slog.LevelInfo) {
		t.Error("Enabled(INFO) = false, want true")
	}

	err := h.Handle(ctx, slog.Record{Level: slog.LevelInfo, Message: "info"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Handle(INFO) error = %v, want boom", err)
	}
	if first.getCount() != 1 || second.getCount() != 0 {
		t.Fatalf("info counts = %d, %d; want 1, 0", first.getCount(), second.getCount())
	}

	err = h.Handle(ctx, slog.Record{Level: slog.LevelError, Message: "error"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Handle(ERROR) error = %v, want boom", err)
	}
	if first.getCount() != 2 || second.getCount() != 1 {
		t.Fatalf("error counts = %d, %d; want 2, 1", first.getCount(), second.getCount())
	}
}

func TestFanoutHandlerPropagatesWithAttrsAndWithGroup(t *testing.T) {
	first := &testSlogHandler{}
	second := &testSlogHandler{}
	h := newFanoutHandler(first, second).
		WithAttrs([]slog.Attr{slog.String("service", "trade-tracker")}).
		WithGroup("req")
	if err := h.Handle(context.Background(), slog.Record{Level: slog.LevelInfo, Message: "hi"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if first.getCount() != 1 || second.getCount() != 1 {
		t.Fatalf("counts = %d, %d; want 1, 1", first.getCount(), second.getCount())
	}
}
