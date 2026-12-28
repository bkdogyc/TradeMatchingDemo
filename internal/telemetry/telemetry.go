package telemetry

import (
	"context"
	"log/slog"
	"os"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
)

// defaultEndpoint 是未設定收集端位址時的目的地。SDK 自己的預設會使用 TLS。
const defaultEndpoint = "http://127.0.0.1:4317"

// Telemetry 是進行中的指標匯出。
type Telemetry struct {
	Metrics  *Metrics
	provider *sdkmetric.MeterProvider
}

// Start 開始在背景定期匯出指標，不等待連線建立。
//
// 收集端位址、匯出週期與服務名稱可用 OpenTelemetry 的標準環境變數設定。
// 匯出失敗只寫到 logger。不設定 OpenTelemetry 的全域物件。
func Start(ctx context.Context, symbols []string, queueLength func(symbol string) int, logger *slog.Logger) (*Telemetry, error) {
	var options []otlpmetricgrpc.Option
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") == "" {
		options = append(options, otlpmetricgrpc.WithEndpointURL(defaultEndpoint))
	}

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

	exporter, err := otlpmetricgrpc.New(ctx, options...)
	if err != nil {
		return nil, err
	}
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(loggingExporter{exporter, logger})),
		// 屬性值都來自有限集合，不設時間序列上限，交易對很多時也不會併入溢位序列。
		sdkmetric.WithCardinalityLimit(0),
	)
	metrics, err := NewMetrics(provider, symbols, queueLength)
	if err != nil {
		provider.Shutdown(ctx)
		return nil, err
	}
	return &Telemetry{Metrics: metrics, provider: provider}, nil
}

// Shutdown 送出尚未匯出的指標並釋放連線，最多等到 ctx 結束。
func (t *Telemetry) Shutdown(ctx context.Context) error {
	return t.provider.Shutdown(ctx)
}

// loggingExporter 把匯出錯誤寫到 logger，不交給 OpenTelemetry 的全域錯誤處理器。
type loggingExporter struct {
	sdkmetric.Exporter
	logger *slog.Logger
}

func (e loggingExporter) Export(ctx context.Context, data *metricdata.ResourceMetrics) error {
	if err := e.Exporter.Export(ctx, data); err != nil {
		e.logger.Error("匯出失敗", "error", err)
	}
	return nil
}
