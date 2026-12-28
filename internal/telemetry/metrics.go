// Package telemetry 定義服務的指標，並以 OTLP 匯出。
package telemetry

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// durationBounds 是耗時分布的分界（秒）：1 微秒到 10 秒，每個數量級取 1、2.5、5。
var durationBounds = []float64{
	0.000001, 0.0000025, 0.000005,
	0.00001, 0.000025, 0.00005,
	0.0001, 0.00025, 0.0005,
	0.001, 0.0025, 0.005,
	0.01, 0.025, 0.05,
	0.1, 0.25, 0.5,
	1, 2.5, 5,
	10,
}

var (
	phaseNames   = []string{"validate", "backpressure", "queue", "match", "deliver", "send"}
	symbolPhases = []string{"queue", "match", "deliver"}
	commandTypes = []string{"limit", "market", "cancel"}
)

type symbolKey struct{ name, symbol string }

// Metrics 記錄服務的指標，可由多個 goroutine 同時使用。
//
// 傳入未在建立時列出的交易對一律忽略，客戶端因此無法製造新的時間序列。
type Metrics struct {
	phaseDuration   metric.Float64Histogram
	requestDuration metric.Float64Histogram
	commands        metric.Int64Counter
	rejections      metric.Int64Counter
	trades          metric.Int64Counter
	streams         metric.Int64UpDownCounter

	// 以下屬性組合建立後唯讀，重複使用以免每則請求重新配置。
	phases       map[string][]metric.RecordOption
	symbolPhases map[symbolKey][]metric.RecordOption
	commandAttrs map[symbolKey][]metric.AddOption
	tradeAttrs   map[string][]metric.AddOption
}

// NewMetrics 在 provider 建立指標。queueLength 只在匯出時呼叫。
func NewMetrics(provider metric.MeterProvider, symbols []string, queueLength func(symbol string) int) (*Metrics, error) {
	meter := provider.Meter("tradematching")
	m := &Metrics{
		phases:       map[string][]metric.RecordOption{},
		symbolPhases: map[symbolKey][]metric.RecordOption{},
		commandAttrs: map[symbolKey][]metric.AddOption{},
		tradeAttrs:   map[string][]metric.AddOption{},
	}

	var err error
	histogram := func(name, description string) metric.Float64Histogram {
		h, e := meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithDescription(description),
			metric.WithExplicitBucketBoundaries(durationBounds...))
		if err == nil {
			err = e
		}
		return h
	}
	counter := func(name, description string) metric.Int64Counter {
		c, e := meter.Int64Counter(name, metric.WithDescription(description))
		if err == nil {
			err = e
		}
		return c
	}
	m.phaseDuration = histogram("matching.phase.duration", "各階段耗時")
	m.requestDuration = histogram("matching.request.duration", "請求總時間")
	m.commands = counter("matching.commands", "送入撮合的有效指令")
	m.rejections = counter("matching.rejections", "被拒絕的指令")
	m.trades = counter("matching.trades", "成交筆數")
	if err != nil {
		return nil, err
	}
	m.streams, err = meter.Int64UpDownCounter("matching.streams.active", metric.WithDescription("開啟中的串流數"))
	if err != nil {
		return nil, err
	}

	for _, phase := range phaseNames {
		m.phases[phase] = []metric.RecordOption{metric.WithAttributeSet(attribute.NewSet(attribute.String("phase", phase)))}
	}
	queueAttrs := make([]metric.ObserveOption, len(symbols))
	for i, symbol := range symbols {
		attr := attribute.String("symbol", symbol)
		for _, phase := range symbolPhases {
			m.symbolPhases[symbolKey{phase, symbol}] = []metric.RecordOption{
				metric.WithAttributeSet(attribute.NewSet(attribute.String("phase", phase), attr))}
		}
		for _, kind := range commandTypes {
			m.commandAttrs[symbolKey{kind, symbol}] = []metric.AddOption{
				metric.WithAttributeSet(attribute.NewSet(attribute.String("type", kind), attr))}
		}
		m.tradeAttrs[symbol] = []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(attr))}
		queueAttrs[i] = metric.WithAttributeSet(attribute.NewSet(attr))
	}

	symbols = append([]string(nil), symbols...)
	_, err = meter.Int64ObservableGauge("matching.queue.length",
		metric.WithDescription("等待撮合的批次數"),
		metric.WithInt64Callback(func(_ context.Context, observer metric.Int64Observer) error {
			for i, symbol := range symbols {
				observer.Observe(int64(queueLength(symbol)), queueAttrs[i])
			}
			return nil
		}))
	if err != nil {
		return nil, err
	}
	return m, nil
}

// Phase 記錄不分交易對的階段耗時：validate、backpressure、send。
func (m *Metrics) Phase(phase string, d time.Duration) {
	if options, ok := m.phases[phase]; ok {
		m.phaseDuration.Record(context.Background(), d.Seconds(), options...)
	}
}

// SymbolPhase 記錄單一交易對的階段耗時：queue、match、deliver。
func (m *Metrics) SymbolPhase(phase, symbol string, d time.Duration) {
	if options, ok := m.symbolPhases[symbolKey{phase, symbol}]; ok {
		m.phaseDuration.Record(context.Background(), d.Seconds(), options...)
	}
}

// Request 記錄一則請求的總時間。
func (m *Metrics) Request(total time.Duration) {
	m.requestDuration.Record(context.Background(), total.Seconds())
}

// Commands 累計 n 個送入撮合的指令。kind 是 limit、market 或 cancel。
func (m *Metrics) Commands(kind, symbol string, n int) {
	if options, ok := m.commandAttrs[symbolKey{kind, symbol}]; ok && n > 0 {
		m.commands.Add(context.Background(), int64(n), options...)
	}
}

// Rejections 累計 n 個被拒絕的指令。reason 必須來自固定的列舉值。
func (m *Metrics) Rejections(reason string, n int) {
	if n > 0 {
		m.rejections.Add(context.Background(), int64(n), metric.WithAttributes(attribute.String("reason", reason)))
	}
}

// Trades 累計 n 筆成交。
func (m *Metrics) Trades(symbol string, n int) {
	if options, ok := m.tradeAttrs[symbol]; ok && n > 0 {
		m.trades.Add(context.Background(), int64(n), options...)
	}
}

// StreamStarted 將開啟中的串流數加一。
func (m *Metrics) StreamStarted() {
	m.streams.Add(context.Background(), 1)
}

// StreamEnded 將開啟中的串流數減一。
func (m *Metrics) StreamEnded() {
	m.streams.Add(context.Background(), -1)
}
