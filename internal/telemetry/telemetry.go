package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// defaultEndpoint 是未設定收集端位址時的目的地。SDK 自己的預設會使用 TLS。
const defaultEndpoint = "http://127.0.0.1:4317"

// defaultSampleRatio 是未設定 OTEL_TRACES_SAMPLER 時的追蹤取樣比例。
const defaultSampleRatio = 0.01

// scopeName 是追蹤與記錄的來源名稱。
const scopeName = "tradematching"

// Telemetry 是進行中的指標、追蹤與記錄匯出。
type Telemetry struct {
	Metrics *Metrics
	Tracer  trace.Tracer

	logs      slog.Handler
	shutdowns []func(context.Context) error
}

// Start 開始在背景匯出指標、追蹤與記錄，不等待連線建立。
//
// 收集端位址、取樣方式、指標匯出週期與服務名稱可用 OpenTelemetry 的標準環境變數設定。
// 匯出失敗只寫到 logger；logger 不可是 Logger 回傳的記錄器，否則失敗訊息會再送往收集端。
// 不設定 OpenTelemetry 的全域物件。
func Start(ctx context.Context, symbols []string, queueLength func(symbol string) int, logger *slog.Logger) (*Telemetry, error) {
	// 後面的選項優先，因此環境變數可以覆寫服務名稱。
	res, err := resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", "tradematching")),
		resource.WithTelemetrySDK(),
		resource.WithFromEnv(),
	)
	if err != nil {
		// 環境變數格式有誤時仍回傳其餘可用的屬性。
		logger.Error("讀取資源屬性失敗", "error", err)
	}

	t := &Telemetry{}
	// 中途失敗時停止已經建立的部分。
	fail := func(err error) (*Telemetry, error) {
		t.Shutdown(ctx)
		return nil, err
	}

	var metricOptions []otlpmetricgrpc.Option
	if useDefaultEndpoint("METRICS") {
		metricOptions = append(metricOptions, otlpmetricgrpc.WithEndpointURL(defaultEndpoint))
	}
	metricExporter, err := otlpmetricgrpc.New(ctx, metricOptions...)
	if err != nil {
		return fail(err)
	}
	meters := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(loggingExporter{metricExporter, logger})),
		// 屬性值都來自有限集合，不設時間序列上限，交易對很多時也不會併入溢位序列。
		sdkmetric.WithCardinalityLimit(0),
	)
	t.shutdowns = append(t.shutdowns, meters.Shutdown)
	if t.Metrics, err = NewMetrics(meters, symbols, queueLength); err != nil {
		return fail(err)
	}

	var traceOptions []otlptracegrpc.Option
	if useDefaultEndpoint("TRACES") {
		traceOptions = append(traceOptions, otlptracegrpc.WithEndpointURL(defaultEndpoint))
	}
	spanExporter, err := otlptracegrpc.New(ctx, traceOptions...)
	if err != nil {
		return fail(err)
	}
	providerOptions := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		// 佇列滿時丟棄，不阻塞下單。
		sdktrace.WithBatcher(loggingSpanExporter{spanExporter, logger}),
	}
	// 有設定時不傳 sampler，交給 SDK 解析。
	if os.Getenv("OTEL_TRACES_SAMPLER") == "" {
		providerOptions = append(providerOptions, sdktrace.WithSampler(sdktrace.TraceIDRatioBased(defaultSampleRatio)))
	}
	tracers := sdktrace.NewTracerProvider(providerOptions...)
	t.shutdowns = append(t.shutdowns, tracers.Shutdown)
	t.Tracer = tracers.Tracer(scopeName)

	var logOptions []otlploggrpc.Option
	if useDefaultEndpoint("LOGS") {
		logOptions = append(logOptions, otlploggrpc.WithEndpointURL(defaultEndpoint))
	}
	logExporter, err := otlploggrpc.New(ctx, logOptions...)
	if err != nil {
		return fail(err)
	}
	loggers := sdklog.NewLoggerProvider(
		sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(loggingLogExporter{logExporter, logger})),
	)
	t.shutdowns = append(t.shutdowns, loggers.Shutdown)
	t.logs = otelslog.NewHandler(scopeName, otelslog.WithLoggerProvider(loggers))

	return t, nil
}

// useDefaultEndpoint 回報 signal 是否沒有設定任何收集端位址。
func useDefaultEndpoint(signal string) bool {
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") == ""
}

// Shutdown 送出尚未匯出的資料並釋放連線，最多等到 ctx 結束。
func (t *Telemetry) Shutdown(ctx context.Context) error {
	// 同時停止，其中一種訊號卡住時不占用其他訊號的時間。
	errs := make([]error, len(t.shutdowns))
	var wg sync.WaitGroup
	for i, shutdown := range t.shutdowns {
		wg.Go(func() { errs[i] = shutdown(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// loggingExporter 把匯出錯誤寫到 logger，不交給 OpenTelemetry 的全域錯誤處理器。
type loggingExporter struct {
	sdkmetric.Exporter
	logger *slog.Logger
}

func (e loggingExporter) Export(ctx context.Context, data *metricdata.ResourceMetrics) error {
	logExportError(e.logger, "metrics", e.Exporter.Export(ctx, data))
	return nil
}

// loggingSpanExporter 是追蹤版的 loggingExporter。
type loggingSpanExporter struct {
	sdktrace.SpanExporter
	logger *slog.Logger
}

func (e loggingSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if len(spans) > 0 {
		logExportError(e.logger, "traces", e.SpanExporter.ExportSpans(ctx, spans))
	}
	return nil
}

// loggingLogExporter 是記錄版的 loggingExporter。
type loggingLogExporter struct {
	sdklog.Exporter
	logger *slog.Logger
}

func (e loggingLogExporter) Export(ctx context.Context, records []sdklog.Record) error {
	if len(records) > 0 {
		logExportError(e.logger, "logs", e.Exporter.Export(ctx, records))
	}
	return nil
}

func logExportError(logger *slog.Logger, signal string, err error) {
	if err != nil {
		logger.Error("匯出失敗", "signal", signal, "error", err)
	}
}
