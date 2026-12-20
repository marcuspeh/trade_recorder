// Logging setup for the trade tracker service.
//
// Logs are emitted as structured JSON on stdout via log/slog. When the
// logging Kafka SDK is enabled (LOG_DISABLED is false), every record is also
// forwarded to the logging pipeline through loggingsdk.LoggingHandler, which
// mirrors config_store attaching its LoggingHandler to the root logger while
// keeping local output. Records carry the correlation id bound to their
// context via loggingsdk.WithLogID (stdout logs include it as log_id).
//
// Correlation ids come from the request-id middleware (loggingsdk.WithLogID);
// background work can use withLogIDScope to bind or generate one.
package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"

	loggingsdk "github.com/marcuspeh/logging/sdk/go"

	"github.com/marcuspeh/trade_recorder/backend/app/config"
)

var (
	loggingMu            sync.Mutex
	loggingLogger        *slog.Logger
	loggingClient        *loggingsdk.Client
	loggingStdoutHandler slog.Handler
	loggingSDKGate       *sdkGate
)

// setupLogging configures the process default slog logger. It is idempotent
// and safe for concurrent use: subsequent calls return the configured logger
// without rebuilding the SDK client.
//
// SDK construction errors fall back to stdout-only logging and are reported on
// stdout, mirroring config_store's stdlib fallback; setup never fails startup.
func setupLogging(settings config.Settings) *slog.Logger {
	return setupLoggingTo(settings, os.Stdout)
}

func setupLoggingTo(settings config.Settings, stdout io.Writer) *slog.Logger {
	loggingMu.Lock()
	defer loggingMu.Unlock()

	if loggingLogger != nil {
		return loggingLogger
	}

	level := parseSlogLevel(settings.LogLevel)
	stdoutHandler := &logIDHandler{next: slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level})}
	stdoutLogger := slog.New(stdoutHandler)
	loggingStdoutHandler = stdoutHandler

	var handler slog.Handler = stdoutHandler
	if !settings.LogDisabled {
		// The Go SDK hardcodes the "logs" topic; LOG_TOPIC is kept for env
		// parity with config_store, so warn when a different value is set.
		if settings.LogTopic != "logs" {
			stdoutLogger.Warn("LOG_TOPIC is not supported by the logging SDK; events publish to topic \"logs\"",
				"configured_topic", settings.LogTopic)
		}
		sdkLevel, _ := loggingsdk.ParseLevel(settings.LogLevel)
		client, err := loggingsdk.New(
			settings.LogKafkaBrokers,
			settings.LogProject,
			loggingsdk.WithAsync(settings.LogAsyncCapacity),
			loggingsdk.WithFlushInterval(settings.LogFlushInterval),
			loggingsdk.WithMinLevel(sdkLevel),
			loggingsdk.WithLogger(stdoutLogger),
		)
		if err != nil {
			stdoutLogger.Warn("logging SDK unavailable; continuing with stdout only", "err", err)
		} else {
			gate := newSDKGate()
			loggingClient = client
			loggingSDKGate = gate
			handler = newFanoutHandler(stdoutHandler, newGatedHandler(gate, loggingsdk.LoggingHandler(client)))
		}
	}

	logger := slog.New(handler)
	loggingLogger = logger
	slog.SetDefault(logger)
	return logger
}

// shutdownLogging flushes and closes the logging SDK client. It is safe to
// call when logging is disabled or already shut down. Call it on graceful
// shutdown after producers have stopped; a later setupLogging re-initialises.
//
// Before closing the client, the default logger is switched back to stdout-only
// and the SDK handler is gated shut, so records emitted after (or racing with)
// shutdown never reach the closed client — the SDK panics in sync mode and
// silently drops in async mode.
func shutdownLogging() error {
	loggingMu.Lock()
	defer loggingMu.Unlock()

	if loggingStdoutHandler != nil {
		slog.SetDefault(slog.New(loggingStdoutHandler))
	}
	loggingLogger = nil
	if loggingSDKGate != nil {
		loggingSDKGate.close()
		loggingSDKGate = nil
	}
	if loggingClient == nil {
		return nil
	}
	client := loggingClient
	loggingClient = nil
	return client.Close()
}

// withLogIDScope returns a context carrying a correlation id for background
// work, mirroring config_store's log_id_scope. An already-bound id in ctx is
// reused so nested scopes keep the outer id; otherwise requestID is used when
// non-empty, or a fresh loggingsdk.NewLogID() is generated. The resolved id is
// returned alongside the context.
func withLogIDScope(ctx context.Context, requestID string) (context.Context, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if existing := logIDFromContext(ctx); existing != "" {
		return ctx, existing
	}
	if requestID == "" {
		requestID = loggingsdk.NewLogID()
	}
	return loggingsdk.WithLogID(ctx, requestID), requestID
}

func logIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(loggingsdk.LogIDKey).(string); ok {
		return id
	}
	return ""
}

func parseSlogLevel(name string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN", "WARNING":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// logIDHandler adds the context's correlation id as a log_id attribute so
// stdout logs are searchable by request id like the Kafka events.
type logIDHandler struct {
	next slog.Handler
}

func (h *logIDHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *logIDHandler) Handle(ctx context.Context, record slog.Record) error {
	if id := logIDFromContext(ctx); id != "" {
		hasLogID := false
		record.Attrs(func(a slog.Attr) bool {
			if a.Key == "log_id" {
				hasLogID = true
				return false
			}
			return true
		})
		if !hasLogID {
			record = record.Clone()
			record.AddAttrs(slog.String("log_id", id))
		}
	}
	return h.next.Handle(ctx, record)
}

func (h *logIDHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &logIDHandler{next: h.next.WithAttrs(attrs)}
}

func (h *logIDHandler) WithGroup(name string) slog.Handler {
	return &logIDHandler{next: h.next.WithGroup(name)}
}

// sdkGate guards the SDK handler across shutdown: close waits for in-flight
// Handle calls and makes later ones no-ops so a closed client is never called.
type sdkGate struct {
	mu     sync.RWMutex
	closed bool
}

func newSDKGate() *sdkGate {
	return &sdkGate{}
}

func (g *sdkGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}

type gatedHandler struct {
	gate *sdkGate
	next slog.Handler
}

func newGatedHandler(gate *sdkGate, next slog.Handler) slog.Handler {
	return &gatedHandler{gate: gate, next: next}
}

func (h *gatedHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *gatedHandler) Handle(ctx context.Context, record slog.Record) error {
	h.gate.mu.RLock()
	defer h.gate.mu.RUnlock()
	if h.gate.closed {
		return nil
	}
	return h.next.Handle(ctx, record)
}

func (h *gatedHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &gatedHandler{gate: h.gate, next: h.next.WithAttrs(attrs)}
}

func (h *gatedHandler) WithGroup(name string) slog.Handler {
	return &gatedHandler{gate: h.gate, next: h.next.WithGroup(name)}
}

// fanoutHandler delivers each record to every child handler, so stdout output
// and the logging SDK stay in sync.
type fanoutHandler struct {
	handlers []slog.Handler
}

func newFanoutHandler(handlers ...slog.Handler) slog.Handler {
	return &fanoutHandler{handlers: handlers}
}

func (h *fanoutHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, handler := range h.handlers {
		if handler.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (h *fanoutHandler) Handle(ctx context.Context, record slog.Record) error {
	var errs []error
	for _, handler := range h.handlers {
		if !handler.Enabled(ctx, record.Level) {
			continue
		}
		if err := handler.Handle(ctx, record); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (h *fanoutHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	handlers := make([]slog.Handler, len(h.handlers))
	for i, handler := range h.handlers {
		handlers[i] = handler.WithAttrs(attrs)
	}
	return &fanoutHandler{handlers: handlers}
}

func (h *fanoutHandler) WithGroup(name string) slog.Handler {
	handlers := make([]slog.Handler, len(h.handlers))
	for i, handler := range h.handlers {
		handlers[i] = handler.WithGroup(name)
	}
	return &fanoutHandler{handlers: handlers}
}
