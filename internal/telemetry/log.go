package telemetry

import (
	"context"
	"errors"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

// Logger 回傳的記錄器把每筆記錄寫到 stderr，同時送往收集端。
//
// 是否記錄以 stderr 的層級設定為準。ctx 帶有已取樣的 span 時，
// stderr 的記錄加上 trace_id 與 span_id；收集端的記錄由 ctx 直接關聯。
func (t *Telemetry) Logger(stderr slog.Handler) *slog.Logger {
	return slog.New(teeHandler{local: stderr, remote: t.logs})
}

// teeHandler 同時寫到兩個 handler。slog.MultiHandler 需要 Go 1.26。
type teeHandler struct {
	local, remote slog.Handler
}

func (h teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.local.Enabled(ctx, level)
}

func (h teeHandler) Handle(ctx context.Context, record slog.Record) error {
	local := record.Clone()
	if span := trace.SpanContextFromContext(ctx); span.IsValid() && span.IsSampled() {
		local.AddAttrs(
			slog.String("trace_id", span.TraceID().String()),
			slog.String("span_id", span.SpanID().String()),
		)
	}
	return errors.Join(h.local.Handle(ctx, local), h.remote.Handle(ctx, record.Clone()))
}

func (h teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return teeHandler{local: h.local.WithAttrs(attrs), remote: h.remote.WithAttrs(attrs)}
}

func (h teeHandler) WithGroup(name string) slog.Handler {
	return teeHandler{local: h.local.WithGroup(name), remote: h.remote.WithGroup(name)}
}
